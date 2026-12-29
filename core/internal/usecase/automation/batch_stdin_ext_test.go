package automation_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/internal/usecase/automation"
	"github.com/wentf9/xops-cli/core/internal/usecase/automation/internal/autoplan"
	"github.com/wentf9/xops-cli/core/ports"
)

func TestAutomation_BatchExec_StdinBroadcast_PlainMultiNode(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newAutoRig(t, autoRigOpts{profile: gate.PolicyProfileDirectOperator})
	defer rig.close()

	want := []byte("line1\nline2\x00binary\n")
	payload := bytes.Clone(want)

	var mu sync.Mutex
	seen := make(map[string][]byte)
	rig.dialer.onCmd = func(_ context.Context, nodeID string, _ execution.CommandPlan, stdin []byte, stdout, _ io.Writer) (execution.ExecutionOutcome, error) {
		mu.Lock()
		seen[nodeID] = bytes.Clone(stdin)
		mu.Unlock()
		_, _ = stdout.Write(stdin)
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}

	targets := []automation.TargetNode{
		makeTargetNode(t, "web-1", "10.20.0.1"),
		makeTargetNode(t, "web-2", "10.20.0.2"),
		makeTargetNode(t, "web-3", "10.20.0.3"),
	}
	rep, err := rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:     targets,
		Command:     makeCmdPlan(t, "cat"),
		StdinData:   payload,
		Concurrency: 3,
		OnTargetsResolved: func(map[inventory.NodeID]string) {
			// Mutate caller buffer after preparation to verify defensive cloning.
			for i := range payload {
				payload[i] = 'X'
			}
		},
	})
	mustOK(t, err, "BatchExec plain stdin broadcast")
	if rep.SucceededCount() != 3 || rep.FailedCount() != 0 {
		t.Fatalf("expected 3 succeeded, got succ=%d fail=%d", rep.SucceededCount(), rep.FailedCount())
	}
	for _, nodeID := range []string{"web-1", "web-2", "web-3"} {
		if !bytes.Equal(seen[nodeID], want) {
			t.Fatalf("node %s stdin = %q, want %q", nodeID, seen[nodeID], want)
		}
	}
	for _, res := range rep.Results() {
		if !bytes.Equal(res.Stdout(), want) {
			t.Fatalf("node %s stdout = %q, want %q", res.NodeID(), res.Stdout(), want)
		}
	}

	// Verify CommandIntent (PlanKindCommand + Argv) with POSIX override also receives StdinData.
	posixProf, err := execution.POSIXLaunchProfile(execution.InterpreterSH, execution.LoginModeInherit)
	mustOK(t, err, "POSIXLaunchProfile")
	intent, err := execution.NewCommandIntent(execution.CommandIntentSpec{
		Kind: execution.PlanKindCommand,
		Argv: []string{"tee", "/dev/null"},
	})
	mustOK(t, err, "NewCommandIntent")
	mu.Lock()
	clear(seen)
	mu.Unlock()
	repIntent, err := rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:           targets[:2],
		CommandIntent:     algebraic.Some(intent),
		ExecutionOverride: algebraic.Some(posixProf),
		StdinData:         want,
		Concurrency:       2,
	})
	mustOK(t, err, "BatchExec CommandIntent stdin broadcast")
	if repIntent.SucceededCount() != 2 {
		t.Fatalf("expected 2 succeeded for CommandIntent, got %d", repIntent.SucceededCount())
	}
	for _, nodeID := range []string{"web-1", "web-2"} {
		if !bytes.Equal(seen[nodeID], want) {
			t.Fatalf("CommandIntent node %s stdin = %q, want %q", nodeID, seen[nodeID], want)
		}
	}
}

func TestAutomation_BatchExec_StdinBroadcast_PrivilegedMultiNode(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	pass := []byte("priv-stdin-secret")
	simEsc := sim.NewSimPrivilegeEscalator()
	simEsc.SetRequiredPassword(pass)
	esc := &trackingBatchEscalator{inner: simEsc}
	vault := sim.NewSimVault(sim.NewSeededRand(9911))
	ref, err := secret.ParseRef("vault/stdin-sudo")
	mustOK(t, err, "ParseRef")
	mustOK(t, secret.WithBytes(bytes.Clone(pass), func(box *secret.SecretBox) error {
		return vault.PutAndVerify(ctx, ref, box)
	}), "PutAndVerify")
	prompt := &countingBatchPrompt{secretBytes: pass}

	rig := newAutoRig(t, autoRigOpts{
		profile:     gate.PolicyProfileDirectOperator,
		escalator:   esc,
		vault:       vault,
		interaction: prompt,
	})
	defer rig.close()

	want := []byte("key=value\nsecret-config=1\n")
	var mu sync.Mutex
	seen := make(map[string][]byte)
	rig.dialer.onCmd = func(_ context.Context, nodeID string, _ execution.CommandPlan, stdin []byte, stdout, _ io.Writer) (execution.ExecutionOutcome, error) {
		mu.Lock()
		seen[nodeID] = bytes.Clone(stdin)
		mu.Unlock()
		_, _ = stdout.Write(stdin)
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}

	targets := []automation.TargetNode{
		makeTargetNode(t, "priv-1", "10.21.0.1"),
		makeTargetNode(t, "priv-2", "10.21.0.2"),
		makeTargetNode(t, "priv-3", "10.21.0.3"),
	}
	sudoPol := mustBatchPrivPolicy(t, inventory.PrivilegePolicySudo, false)

	// 1. Concurrent privileged broadcast using vault secret.
	repVault, err := rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:              targets,
		Command:              makeCmdPlan(t, "tee /etc/demo.conf"),
		StdinData:            want,
		Concurrency:          3,
		Privilege:            algebraic.Some(sudoPol),
		PrivilegePasswordRef: algebraic.Some(ref),
	})
	mustOK(t, err, "BatchExec privileged vault stdin broadcast")
	if repVault.SucceededCount() != 3 || esc.calls != 3 {
		t.Fatalf("expected 3 ok / 3 escalator calls, got succ=%d calls=%d", repVault.SucceededCount(), esc.calls)
	}
	for _, nodeID := range []string{"priv-1", "priv-2", "priv-3"} {
		if !bytes.Equal(seen[nodeID], want) {
			t.Fatalf("privileged vault node %s stdin = %q, want %q", nodeID, seen[nodeID], want)
		}
	}

	// 2. Sequential forced-prompt privileged broadcast.
	mu.Lock()
	clear(seen)
	mu.Unlock()
	repPrompt, err := rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:             targets,
		Command:             makeCmdPlan(t, "tee /etc/demo.conf"),
		StdinData:           want,
		Concurrency:         3,
		Privilege:           algebraic.Some(sudoPol),
		PrivilegePromptMode: ports.PrivilegePromptForce,
	})
	mustOK(t, err, "BatchExec privileged forced-prompt stdin broadcast")
	if repPrompt.SucceededCount() != 3 || prompt.calls.Load() != 1 {
		t.Fatalf("expected 3 ok / 1 prompt, got succ=%d prompts=%d", repPrompt.SucceededCount(), prompt.calls.Load())
	}
	for _, nodeID := range []string{"priv-1", "priv-2", "priv-3"} {
		if !bytes.Equal(seen[nodeID], want) {
			t.Fatalf("privileged prompt node %s stdin = %q, want %q", nodeID, seen[nodeID], want)
		}
	}

	// 3. On-demand deferred prompt retry delivers fresh StdinData from offset 0.
	mu.Lock()
	clear(seen)
	mu.Unlock()
	repRetry, err := rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:     targets[:2],
		Command:     makeCmdPlan(t, "tee /etc/demo.conf"),
		StdinData:   want,
		Concurrency: 2,
		Privilege:   algebraic.Some(sudoPol),
	})
	mustOK(t, err, "BatchExec privileged retry stdin broadcast")
	if repRetry.SucceededCount() != 2 {
		t.Fatalf("expected 2 ok on deferred prompt retry, got %d", repRetry.SucceededCount())
	}
	for _, nodeID := range []string{"priv-1", "priv-2"} {
		if !bytes.Equal(seen[nodeID], want) {
			t.Fatalf("privileged retry node %s stdin = %q, want %q", nodeID, seen[nodeID], want)
		}
	}
}

func TestAutomation_BatchExec_StdinValidation_ScriptConflictAndSizeLimit(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newAutoRig(t, autoRigOpts{profile: gate.PolicyProfileDirectOperator})
	defer rig.close()

	const smallLimit int64 = 64
	limitedSvc, err := automation.NewService(automation.ServiceConfig{
		Gate:           rig.gate,
		Pool:           rig.pool,
		Clock:          rig.clock,
		Entropy:        rig.rng,
		ScopedFS:       rig.scopedFS,
		OperatorReadFS: rig.opReadFS,
		MaxScriptBytes: smallLimit,
	})
	mustOK(t, err, "NewService(MaxScriptBytes=64)")

	targets := []automation.TargetNode{makeTargetNode(t, "val-1", "10.22.0.1")}
	scriptPlan := makeScriptPlan(t, execution.DialectPOSIX, execution.InterpreterSH, "echo ok\n", "")
	scriptIntent, err := execution.NewCommandIntent(execution.CommandIntentSpec{
		Kind:    execution.PlanKindScript,
		Command: "echo ok\n",
	})
	mustOK(t, err, "NewCommandIntent(script)")

	// PlanKindScript (CommandPlan) + non-empty StdinData must fail closed before dialing.
	if _, err := limitedSvc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:   targets,
		Command:   scriptPlan,
		StdinData: []byte("extra"),
	}); !errors.Is(err, automation.ErrInvalidRequest) {
		t.Fatalf("PlanKindScript + StdinData: err = %v, want ErrInvalidRequest", err)
	}
	// PlanKindScript (CommandIntent) + non-empty StdinData must also fail closed.
	if _, err := limitedSvc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:       targets,
		CommandIntent: algebraic.Some(scriptIntent),
		StdinData:     []byte("extra"),
	}); !errors.Is(err, automation.ErrInvalidRequest) {
		t.Fatalf("PlanKindScript intent + StdinData: err = %v, want ErrInvalidRequest", err)
	}
	// Oversize StdinData (> maxScriptBytes) must fail closed with ports.ErrLimitExceeded.
	oversize := bytes.Repeat([]byte("a"), int(smallLimit)+1)
	if _, err := limitedSvc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:   targets,
		Command:   makeCmdPlan(t, "cat"),
		StdinData: oversize,
	}); !errors.Is(err, ports.ErrLimitExceeded) {
		t.Fatalf("oversize StdinData: err = %v, want ports.ErrLimitExceeded", err)
	}
	if rig.dialer.dialCount.Load() != 0 {
		t.Fatalf("validation rejections must not dial, got dialCount=%d", rig.dialer.dialCount.Load())
	}

	// Exact boundary (== maxScriptBytes) must succeed and deliver all bytes.
	exact := bytes.Repeat([]byte("b"), int(smallLimit))
	var gotExact []byte
	rig.dialer.onCmd = func(_ context.Context, _ string, _ execution.CommandPlan, stdin []byte, _ io.Writer, _ io.Writer) (execution.ExecutionOutcome, error) {
		gotExact = bytes.Clone(stdin)
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}
	repExact, err := limitedSvc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:   targets,
		Command:   makeCmdPlan(t, "cat"),
		StdinData: exact,
	})
	mustOK(t, err, "BatchExec exact maxScriptBytes")
	if repExact.SucceededCount() != 1 || !bytes.Equal(gotExact, exact) {
		t.Fatalf("exact boundary failed: succ=%d len=%d", repExact.SucceededCount(), len(gotExact))
	}

	// PlanKindScript with empty StdinData ([]byte{}) must remain allowed.
	repScriptEmpty, err := limitedSvc.BatchExec(ctx, automation.BatchExecRequest{
		Targets:   targets,
		Command:   scriptPlan,
		StdinData: []byte{},
	})
	mustOK(t, err, "BatchExec PlanKindScript + empty StdinData")
	if repScriptEmpty.SucceededCount() != 1 {
		t.Fatalf("expected 1 ok for PlanKindScript + empty StdinData, got %d", repScriptEmpty.SucceededCount())
	}
}

func TestAutomation_BatchExec_StdinGateBinding_SHA256AndZeroCompat(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()

	// 1. Direct autoplan.BuildBatchBinding checks: zero/empty bit-for-bit identity & sha256 sensitivity.
	tn := makeTargetNode(t, "bind-1", "10.23.0.1")
	metas := []autoplan.TargetMeta{{
		NodeID:         tn.NodeID(),
		PolicySubjects: tn.PolicySubjects(),
		Plan:           tn.Plan(),
	}}
	cmdDigest := security.DigestFromSHA256(sha256.Sum256([]byte("cat")))

	bNil, err := autoplan.BuildBatchBinding(autoplan.BatchBindingInput{
		Targets: metas, Concurrency: 2, CommandDigest: cmdDigest, StdinData: nil,
	}, nil)
	mustOK(t, err, "BuildBatchBinding(nil)")
	bEmpty, err := autoplan.BuildBatchBinding(autoplan.BatchBindingInput{
		Targets: metas, Concurrency: 2, CommandDigest: cmdDigest, StdinData: []byte{},
	}, nil)
	mustOK(t, err, "BuildBatchBinding(empty)")
	if _, exists := bNil.Parameters()["stdin_sha256"]; exists {
		t.Fatalf("expected no stdin_sha256 param when StdinData is nil, got %v", bNil.Parameters())
	}
	if _, exists := bEmpty.Parameters()["stdin_sha256"]; exists {
		t.Fatalf("expected no stdin_sha256 param when StdinData is empty, got %v", bEmpty.Parameters())
	}
	dNil, err := bNil.Digest()
	mustOK(t, err, "bNil.Digest")
	dEmpty, err := bEmpty.Digest()
	mustOK(t, err, "bEmpty.Digest")
	if dNil != dEmpty || !bNil.Equal(bEmpty) {
		t.Fatalf("nil vs empty StdinData binding mismatch: %s vs %s", dNil, dEmpty)
	}
	var rawNil, rawEmpty bytes.Buffer
	mustOK(t, bNil.WriteCanonical(&rawNil), "bNil.WriteCanonical")
	mustOK(t, bEmpty.WriteCanonical(&rawEmpty), "bEmpty.WriteCanonical")
	if !bytes.Equal(rawNil.Bytes(), rawEmpty.Bytes()) {
		t.Fatalf("nil vs empty StdinData canonical bytes mismatch:\nnil:   %x\nempty: %x", rawNil.Bytes(), rawEmpty.Bytes())
	}

	dataA := []byte("alpha\n")
	dataB := []byte("beta\n")
	sumA := sha256.Sum256(dataA)
	sumB := sha256.Sum256(dataB)
	wantHexA := hex.EncodeToString(sumA[:])
	wantHexB := hex.EncodeToString(sumB[:])

	bA, err := autoplan.BuildBatchBinding(autoplan.BatchBindingInput{
		Targets: metas, Concurrency: 2, CommandDigest: cmdDigest, StdinData: dataA,
	}, nil)
	mustOK(t, err, "BuildBatchBinding(A)")
	bB, err := autoplan.BuildBatchBinding(autoplan.BatchBindingInput{
		Targets: metas, Concurrency: 2, CommandDigest: cmdDigest, StdinData: dataB,
	}, nil)
	mustOK(t, err, "BuildBatchBinding(B)")
	if got := bA.Parameters()["stdin_sha256"]; got != wantHexA {
		t.Fatalf("stdin_sha256(A) = %q, want %q", got, wantHexA)
	}
	if got := bB.Parameters()["stdin_sha256"]; got != wantHexB {
		t.Fatalf("stdin_sha256(B) = %q, want %q", got, wantHexB)
	}
	dA, err := bA.Digest()
	mustOK(t, err, "bA.Digest")
	dB, err := bB.Digest()
	mustOK(t, err, "bB.Digest")
	if dA == dNil || dA == dB {
		t.Fatalf("expected distinct binding digests for empty/A/B: nil=%s A=%s B=%s", dNil, dA, dB)
	}

	// 2. End-to-end Gate approval & strict-path canonicalization + zero-StdinData streams.Stdin==nil check.
	rig := newAutoRig(t, autoRigOpts{
		profile:        gate.PolicyProfileStrictAgent,
		approvalThresh: security.RiskModerate,
	})
	defer rig.close()
	workDir, err := pathalg.ParseRemotePath("/tmp")
	mustOK(t, err, "ParseRemotePath")
	mustOK(t, rig.dialer.rfsFor("bind-1", rig.clock).MkdirAll(ctx, workDir, 0o755), "MkdirAll(/tmp)")

	var sawStdinNil bool
	rig.dialer.onCmd = func(_ context.Context, _ string, _ execution.CommandPlan, stdin []byte, _ io.Writer, _ io.Writer) (execution.ExecutionOutcome, error) {
		sawStdinNil = stdin == nil
		return execution.NewOutcomeCompleted(execution.NewExitCode(0), false)
	}
	posixProf, err := execution.POSIXLaunchProfile(execution.InterpreterSH, execution.LoginModeInherit)
	mustOK(t, err, "POSIXLaunchProfile")
	cmdWithWD, err := execution.NewCommandPlan(execution.CommandPlanSpec{
		Kind:    execution.PlanKindCommand,
		Profile: posixProf,
		Command: "cat",
		WorkDir: algebraic.Some(workDir),
	})
	mustOK(t, err, "NewCommandPlan(wd)")

	apprNil := newAutoApprover(ports.ApprovalDecisionApproved)
	_, err = rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets: []automation.TargetNode{tn}, Command: cmdWithWD, Approver: apprNil,
	})
	mustOK(t, err, "BatchExec Gate(nil stdin)")
	if !sawStdinNil {
		t.Fatalf("expected streams.Stdin == nil when StdinData is empty")
	}
	envNilBind := apprNil.LastRequest().Envelope().Binding()
	if _, exists := envNilBind.Parameters()["stdin_sha256"]; exists {
		t.Fatalf("Gate envelope should omit stdin_sha256 when empty, got %v", envNilBind.Parameters())
	}

	apprA := newAutoApprover(ports.ApprovalDecisionApproved)
	_, err = rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets: []automation.TargetNode{tn}, Command: cmdWithWD, StdinData: dataA, Approver: apprA,
	})
	mustOK(t, err, "BatchExec Gate(stdin A)")
	envABind := apprA.LastRequest().Envelope().Binding()
	if got := envABind.Parameters()["stdin_sha256"]; got != wantHexA {
		t.Fatalf("Gate envelope stdin_sha256(A) = %q, want %q", got, wantHexA)
	}

	apprB := newAutoApprover(ports.ApprovalDecisionApproved)
	_, err = rig.svc.BatchExec(ctx, automation.BatchExecRequest{
		Targets: []automation.TargetNode{tn}, Command: cmdWithWD, StdinData: dataB, Approver: apprB,
	})
	mustOK(t, err, "BatchExec Gate(stdin B)")
	envBBind := apprB.LastRequest().Envelope().Binding()
	if got := envBBind.Parameters()["stdin_sha256"]; got != wantHexB {
		t.Fatalf("Gate envelope stdin_sha256(B) = %q, want %q", got, wantHexB)
	}
	dEnvNil, err := envNilBind.Digest()
	mustOK(t, err, "envNilBind.Digest")
	dEnvA, err := envABind.Digest()
	mustOK(t, err, "envABind.Digest")
	dEnvB, err := envBBind.Digest()
	mustOK(t, err, "envBBind.Digest")
	if dEnvA == dEnvNil || dEnvA == dEnvB {
		t.Fatalf("Gate binding digest must change when StdinData changes")
	}
}
