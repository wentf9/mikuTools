package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/engine"
	"github.com/wentf9/xops-cli/core/ports"
)

type batchStdinCaptureDialer struct {
	ports.DialerPort
	mu            sync.Mutex
	seenByNode    map[string][]byte
	sawNilByNode  map[string]bool
	sessionOpened int
}

type batchStdinCaptureConn struct {
	ports.TransportConn
	nodeID string
	owner  *batchStdinCaptureDialer
}

type batchStdinCaptureSession struct {
	nodeID string
	owner  *batchStdinCaptureDialer
	stdin  []byte
	stdout io.Writer
}

func (d *batchStdinCaptureDialer) DialHop(ctx context.Context, hop plan.HopSpec, dig plan.HopDigest, parent ports.TransportConn) (ports.TransportConn, error) {
	if wrapped, ok := parent.(*batchStdinCaptureConn); ok {
		parent = wrapped.TransportConn
	}
	conn, err := d.DialerPort.DialHop(ctx, hop, dig, parent)
	if err != nil {
		return nil, err
	}
	return &batchStdinCaptureConn{TransportConn: conn, nodeID: hop.NodeID(), owner: d}, nil
}

func (c *batchStdinCaptureConn) OpenSession(_ context.Context) (ports.RemoteSession, error) {
	if !c.IsAlive() {
		return nil, ports.ErrClosed
	}
	c.owner.mu.Lock()
	c.owner.sessionOpened++
	c.owner.mu.Unlock()
	return &batchStdinCaptureSession{nodeID: c.nodeID, owner: c.owner}, nil
}

func (*batchStdinCaptureSession) StdinPipe() (io.WriteCloser, error) {
	return nil, ports.ErrUnsupported
}
func (*batchStdinCaptureSession) StdoutPipe() (io.Reader, error) { return nil, ports.ErrUnsupported }
func (*batchStdinCaptureSession) StderrPipe() (io.Reader, error) { return nil, ports.ErrUnsupported }
func (*batchStdinCaptureSession) StartShell(context.Context, ports.ExecStreams) error {
	return ports.ErrUnsupported
}
func (*batchStdinCaptureSession) ResizePTY(context.Context, ports.TerminalSize) error { return nil }
func (*batchStdinCaptureSession) Signal(context.Context, string) error                { return nil }
func (*batchStdinCaptureSession) Close() error                                        { return nil }

func (s *batchStdinCaptureSession) Start(_ context.Context, cmd execution.CommandPlan, streams ports.ExecStreams) error {
	if err := ports.ValidateExecStreamsForPlan(cmd, streams, false); err != nil {
		return err
	}
	s.stdout = streams.Stdout
	var raw []byte
	isNil := streams.Stdin == nil
	if streams.Stdin != nil {
		var err error
		if raw, err = io.ReadAll(streams.Stdin); err != nil {
			return err
		}
	}
	s.stdin = raw
	s.owner.mu.Lock()
	s.owner.seenByNode[s.nodeID] = bytes.Clone(raw)
	s.owner.sawNilByNode[s.nodeID] = isNil
	s.owner.mu.Unlock()
	return nil
}

func (s *batchStdinCaptureSession) Wait(_ context.Context) (execution.ExecutionOutcome, error) {
	if s.stdout != nil {
		_, _ = s.stdout.Write(s.stdin)
	}
	return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
}

func seedBatchStdinTargets(t *testing.T, ctx context.Context, eng *engine.Engine) []engine.ResolvedTarget {
	t.Helper()
	auth, err := inventory.NewAuthAgent(algebraic.None[inventory.AgentSpec]())
	if err != nil {
		t.Fatalf("NewAuthAgent: %v", err)
	}
	u, _ := option.ParseUsername("ops")
	iid, _ := inventory.ParseIdentityID("id-stdin")
	identObj, err := inventory.NewIdentity(inventory.IdentitySpec{ID: iid, User: u, Auth: auth})
	if err != nil {
		t.Fatalf("NewIdentity: %v", err)
	}
	if _, err := eng.Inventory().CreateIdentity(ctx, engine.IdentityMutationRequest{Identity: identObj}); err != nil {
		t.Fatalf("CreateIdentity: %v", err)
	}
	var resolved []engine.ResolvedTarget
	for _, spec := range []struct {
		hid, nid, ep string
	}{
		{"h-stdin-1", "n-stdin-1", "10.30.0.1:22"},
		{"h-stdin-2", "n-stdin-2", "10.30.0.2:22"},
	} {
		hid, _ := inventory.ParseHostID(spec.hid)
		ep, _ := netaddr.ParseEndpoint(spec.ep)
		hostObj, err := inventory.NewHost(inventory.HostSpec{ID: hid, Endpoint: ep})
		if err != nil {
			t.Fatalf("NewHost(%s): %v", spec.hid, err)
		}
		if _, err := eng.Inventory().CreateHost(ctx, engine.HostMutationRequest{Host: hostObj}); err != nil {
			t.Fatalf("CreateHost(%s): %v", spec.hid, err)
		}
		nid, _ := inventory.ParseNodeID(spec.nid)
		nodeObj, err := inventory.NewNode(inventory.NodeSpec{
			ID: nid, HostRef: hid, IdentityRef: algebraic.Some(iid), Origin: inventory.NewOriginManaged(),
		})
		if err != nil {
			t.Fatalf("NewNode(%s): %v", spec.nid, err)
		}
		if _, err := eng.Inventory().CreateNode(ctx, engine.NodeMutationRequest{Node: nodeObj}); err != nil {
			t.Fatalf("CreateNode(%s): %v", spec.nid, err)
		}
		rt, err := eng.Session().ResolveTarget(ctx, engine.ResolveTargetRequest{Target: spec.nid})
		if err != nil {
			t.Fatalf("ResolveTarget(%s): %v", spec.nid, err)
		}
		resolved = append(resolved, rt)
	}
	return resolved
}

func TestEngine_AutomationFacade_BatchExec_StdinCloneBroadcastAndErrors(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newFullSimRig(t, engine.PolicyProfileDirectOperator, security.RiskDangerous, false)
	defer rig.close(t)

	capDialer := &batchStdinCaptureDialer{
		DialerPort:   rig.dialer.inner,
		seenByNode:   make(map[string][]byte),
		sawNilByNode: make(map[string]bool),
	}
	eng, err := engine.New(engine.Config{
		Security: engine.SecurityConfig{
			Profile:   engine.PolicyProfileDirectOperator,
			Guardrail: engine.DefaultGuardrailConfig(),
			AuditSink: rig.auditSink,
		},
		Runtime: engine.RuntimeConfig{
			Clock:    rig.clk,
			Entropy:  rig.rng.Fork(),
			ScopedFS: rig.scopedFS,
		},
		Storage: engine.StorageConfig{
			InventoryStore: rig.invStore,
			JournalStore:   rig.journalStore,
		},
		Network: engine.NetworkConfig{Dialer: capDialer},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() { _ = eng.Close(context.Background()) }()

	resolved := seedBatchStdinTargets(t, ctx, eng)
	cmd, err := execution.NewCommandPlan(execution.CommandPlanSpec{
		Kind:    execution.PlanKindCommand,
		Profile: execution.DefaultServerLaunchProfile(),
		Command: "cat",
	})
	if err != nil {
		t.Fatalf("NewCommandPlan: %v", err)
	}

	// 1. Multi-node stdin broadcast + verify automation service clones StdinData defensively.
	want := []byte("engine-facade-stdin-payload\nsecond-line\n")
	callerBuf := bytes.Clone(want)
	rep, err := eng.Automation().BatchExec(ctx, engine.BatchExecRequest{
		Targets:     resolved,
		Command:     cmd,
		StdinData:   callerBuf,
		Concurrency: 2,
		OnTargetsResolved: func(map[inventory.NodeID]string) {
			for i := range callerBuf {
				callerBuf[i] = 'Z'
			}
		},
	})
	if err != nil || rep.SucceededCount() != 2 {
		t.Fatalf("BatchExec(stdin): err=%v succ=%d", err, rep.SucceededCount())
	}
	for _, nid := range []string{"n-stdin-1", "n-stdin-2"} {
		if !bytes.Equal(capDialer.seenByNode[nid], want) || capDialer.sawNilByNode[nid] {
			t.Fatalf("node %s stdin = %q nil=%v, want %q", nid, capDialer.seenByNode[nid], capDialer.sawNilByNode[nid], want)
		}
	}

	// 2. Zero StdinData backwards compatibility: Stdin stream must remain nil.
	repEmpty, err := eng.Automation().BatchExec(ctx, engine.BatchExecRequest{
		Targets: resolved[:1],
		Command: cmd,
	})
	if err != nil || repEmpty.SucceededCount() != 1 || !capDialer.sawNilByNode["n-stdin-1"] {
		t.Fatalf("BatchExec(empty stdin): err=%v succ=%d sawNil=%v", err, repEmpty.SucceededCount(), capDialer.sawNilByNode["n-stdin-1"])
	}

	// 3. PlanKindScript + StdinData maps to engine.ErrInvalidRequest.
	prof, err := execution.POSIXLaunchProfile(execution.InterpreterSH, execution.LoginModeInherit)
	if err != nil {
		t.Fatalf("POSIXLaunchProfile: %v", err)
	}
	scriptCmd, err := execution.NewCommandPlan(execution.CommandPlanSpec{
		Kind: execution.PlanKindScript, Profile: prof, Command: "echo hi\n",
	})
	if err != nil {
		t.Fatalf("NewCommandPlan(script): %v", err)
	}
	if _, err := eng.Automation().BatchExec(ctx, engine.BatchExecRequest{
		Targets: resolved[:1], Command: scriptCmd, StdinData: []byte("nope"),
	}); !errors.Is(err, engine.ErrInvalidRequest) {
		t.Fatalf("PlanKindScript + StdinData: err = %v, want engine.ErrInvalidRequest", err)
	}

	// 4. Oversize StdinData (> default 4 MiB) maps to engine.ErrLimitExceeded.
	if _, err := eng.Automation().BatchExec(ctx, engine.BatchExecRequest{
		Targets: resolved[:1], Command: cmd, StdinData: make([]byte, (4<<20)+1),
	}); !errors.Is(err, engine.ErrLimitExceeded) {
		t.Fatalf("oversize StdinData: err = %v, want engine.ErrLimitExceeded", err)
	}
}
