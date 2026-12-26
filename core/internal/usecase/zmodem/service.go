package zmodem

import (
	"context"
	"strconv"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/opstream"
	"github.com/wentf9/xops-cli/core/ports"
)

// Service orchestrates Gate-authorized remote ZMODEM transfers and local stdio
// rz/sz execution using injected core ports.
//
//xops:opaque
//xops:failclosed
type Service struct {
	gate                  gate.Authorizer
	pool                  *pool.Pool
	clock                 ports.Clock
	entropy               ports.Entropy
	env                   ports.EnvPort
	scopedFS              ports.ScopedRootFS
	operatorReadFS        ports.OperatorReadFS
	terminal              ports.TerminalPort
	interaction           ports.InteractionPort
	filePicker            ports.FilePickerPort
	escalator             ports.PrivilegeEscalationPort
	vault                 ports.SecretVault
	shellProbe            ports.ShellProbePort
	muxSocket             ports.MuxSocketPort
	diagnosticSink        ports.DiagnosticSink
	verifiedPrivilegeHook VerifiedPrivilegeHook
	bus                   *events.SystemBus
	defaultConfig         domzmodem.Config
	valid                 bool
}

// NewService constructs a validated ZMODEM usecase service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Gate == nil || cfg.Pool == nil || cfg.Pool.IsClosed() || cfg.Clock == nil || cfg.Entropy == nil {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonMissingDep, domi18n.Str("component", "Gate/Pool/Clock/Entropy"))
	}
	if cfg.SystemBus != nil && cfg.SystemBus.IsClosed() {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonComponentClosed, domi18n.Str("component", "SystemBus"))
	}
	defCfg := cfg.DefaultConfig
	if !defCfg.IsValid() {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "DefaultConfig"))
	}
	return &Service{
		gate:                  cfg.Gate,
		pool:                  cfg.Pool,
		clock:                 cfg.Clock,
		entropy:               cfg.Entropy,
		env:                   cfg.Env,
		scopedFS:              cfg.ScopedFS,
		operatorReadFS:        cfg.OperatorReadFS,
		terminal:              cfg.Terminal,
		interaction:           cfg.Interaction,
		filePicker:            cfg.FilePicker,
		escalator:             cfg.Escalator,
		vault:                 cfg.Vault,
		shellProbe:            cfg.ShellProbe,
		muxSocket:             cfg.MuxSocket,
		diagnosticSink:        cfg.DiagnosticSink,
		verifiedPrivilegeHook: cfg.VerifiedPrivilegeHook,
		bus:                   cfg.SystemBus,
		defaultConfig:         defCfg,
		valid:                 true,
	}, nil
}

// IsValid reports whether s was constructed via NewService.
func (s *Service) IsValid() bool { return s != nil && s.valid }

// IsZero reports whether s is nil or uninitialized.
func (s *Service) IsZero() bool { return !s.IsValid() }

// EffectiveConfig resolves the effective ZMODEM configuration by optionally
// applying a validated SessionOverride over the service's default config.
func (s *Service) EffectiveConfig(override algebraic.Option[domzmodem.SessionOverride]) (domzmodem.Config, error) {
	if !s.IsValid() {
		return domzmodem.DisabledConfig(), ErrServiceNotInitialized
	}
	return resolveEffectiveConfig(s.defaultConfig, algebraic.None[domzmodem.Config](), override)
}

// FilePicker returns the configured local FilePickerPort, or nil when unavailable.
func (s *Service) FilePicker() ports.FilePickerPort {
	if !s.IsValid() {
		return nil
	}
	return s.filePicker
}

// MuxSocket returns the configured MuxSocketPort, or nil when unavailable.
func (s *Service) MuxSocket() ports.MuxSocketPort {
	if !s.IsValid() {
		return nil
	}
	return s.muxSocket
}

// DiagnosticSink returns the configured DiagnosticSink, or nil when unavailable.
func (s *Service) DiagnosticSink() ports.DiagnosticSink {
	if !s.IsValid() {
		return nil
	}
	return s.diagnosticSink
}

func (s *Service) checkReadyCtx(ctx context.Context) error {
	if !s.IsValid() {
		return ErrServiceNotInitialized
	}
	if ctx == nil {
		return ErrNilContext
	}
	return ctx.Err()
}

func (s *Service) localStdioDeps() LocalStdioDeps {
	return LocalStdioDeps{
		ScopedFS:       s.scopedFS,
		OperatorReadFS: s.operatorReadFS,
		Terminal:       s.terminal,
		Interaction:    s.interaction,
		Clock:          s.clock,
		Entropy:        s.entropy,
	}
}

func (s *Service) emitDiagnostic(ctx context.Context, nodeID, msg string) {
	if !s.IsValid() || msg == "" {
		return
	}
	if s.diagnosticSink != nil {
		if rec, err := ports.NewDiagnosticRecord(ports.DiagnosticRecordSpec{
			Level:     ports.DiagnosticLevelMin,
			Scope:     "zmodem",
			HostLabel: nodeID,
			Message:   msg,
		}); err == nil {
			s.diagnosticSink.Emit(ctx, rec)
		}
	}
	if s.bus != nil && !s.bus.IsClosed() {
		tid, e1 := security.ParseTraceID("zmodem-service")
		meta, e2 := events.NewEventMeta(events.EventMetaSpec{
			TraceID:    tid,
			OccurredAt: s.clock.Now().UTC().Round(0),
		})
		if e1 == nil && e2 == nil {
			if ev, e3 := events.NewDiagnosticEvent(events.DiagnosticSpec{
				Meta:     meta,
				Scope:    events.DiagnosticScopeTransfer,
				Severity: events.SeverityInfo,
				Code:     "zmodem_diag",
				Message:  msg,
				Attrs:    map[string]string{"node": nodeID},
			}); e3 == nil {
				_ = s.bus.Publish(ev)
			}
		}
	}
}

func resolveEffectiveConfig(
	base domzmodem.Config,
	explicit algebraic.Option[domzmodem.Config],
	override algebraic.Option[domzmodem.SessionOverride],
) (domzmodem.Config, error) {
	cfg := base
	if c, ok := explicit.Get(); ok {
		if !c.IsValid() {
			return domzmodem.DisabledConfig(), domzmodem.ErrInvalidConfig
		}
		cfg = c
	}
	if !cfg.IsValid() {
		return domzmodem.DisabledConfig(), domzmodem.ErrInvalidConfig
	}
	if ov, ok := override.Get(); ok {
		if !ov.IsValid() {
			return domzmodem.DisabledConfig(), domzmodem.ErrInvalidConfig
		}
		var err error
		cfg, err = cfg.ApplyOverride(ov)
		if err != nil {
			return domzmodem.DisabledConfig(), err
		}
	}
	return cfg, nil
}

type remoteAuthSpec struct {
	plan            plan.SealedConnectionPlan
	nodeID          string
	action          string
	summary         string
	auditCommand    string
	paths           []string
	params          map[string]string
	defaultRisk     security.RiskLevel
	requestedRisk   algebraic.Option[security.RiskLevel]
	privilegeActive bool
	approver        ports.ApprovalPort
	stream          *events.OperationStream
}

//xops:syncclosure
func (s *Service) runAuthorizedTransfer(
	ctx context.Context,
	spec remoteAuthSpec,
	fn func(authCtx context.Context, auth gate.Authorized[security.CapTransfer], emitter *opstream.Emitter) (TransferSummary, error),
) (out TransferSummary, finalErr error) {
	defer opstream.CloseStream(spec.stream)
	capKind := security.CapabilityKindOf[security.CapTransfer]()
	boundSpec, err := plan.BindPlanTarget(spec.plan, spec.nodeID, security.OperationBindingSpec{
		Capability:     capKind,
		Tool:           "zmodem",
		Action:         spec.action,
		CanonicalPaths: spec.paths,
		Parameters:     spec.params,
	})
	if err != nil {
		return out, domi18n.WrapSentinel(ErrInvalidRequest, err)
	}
	binding, err := security.NewOperationBinding(boundSpec)
	if err != nil {
		return out, domi18n.WrapSentinel(ErrInvalidRequest, err)
	}
	effRisk := security.EnforceMinRisk(spec.defaultRisk, spec.requestedRisk)
	if spec.privilegeActive {
		effRisk = effRisk.Join(security.RiskDangerous)
	}
	gateReq, err := gate.NewGateRequest[security.CapTransfer](gate.GateRequestSpec[security.CapTransfer]{
		Binding:         binding,
		Risk:            effRisk,
		ScopeSummary:    spec.summary,
		AuditCommand:    spec.auditCommand,
		Paths:           spec.paths,
		CommandTexts:    []string{spec.auditCommand},
		Approver:        spec.approver,
		OperationStream: spec.stream,
	})
	if err != nil {
		return out, err
	}

	var emitter *opstream.Emitter
	startedAt, entered := s.clock.Now().UTC().Round(0), false
	finalErr = gate.ErrOperationPanicked
	defer func() {
		if entered && emitter != nil {
			code, msg := "", "completed"
			if finalErr != nil {
				code = opstream.ClassifyErrorCode(finalErr, "zmodem_error")
				msg = finalErr.Error()
			}
			emitter.EmitCompleted(ctx, capKind, startedAt, nil, finalErr == nil, code, msg)
		}
	}()

	finalErr = gate.WithAuthorized[security.CapTransfer](ctx, s.gate, gateReq, func(authCtx context.Context, auth gate.Authorized[security.CapTransfer]) error {
		entered = true
		startedAt = s.clock.Now().UTC().Round(0)
		emitter = opstream.New(opstream.EmitterSpec{
			Stream:      spec.stream,
			Clock:       s.clock,
			TraceID:     auth.TraceID(),
			OperationID: auth.OperationID(),
			NodeLabel:   spec.nodeID,
			Capability:  capKind,
		})
		if emitter != nil {
			emitter.EmitStarted(authCtx, capKind, "zmodem", spec.action, algebraic.Some(spec.plan.PlanDigest()), spec.summary)
		}
		var runErr error
		out, runErr = fn(authCtx, auth, emitter)
		return runErr
	})
	return out, finalErr
}

func recordFileSubAudit(
	ctx context.Context,
	//xops:borrowed
	auth gate.Authorized[security.CapTransfer],
	connPlan plan.SealedConnectionPlan,
	nodeID, action string,
	res FileTransferResult,
) error {
	params := map[string]string{
		"file_name":         res.FileName,
		"bytes_transferred": strconv.FormatUint(res.BytesTransferred, 10),
		"total_size":        strconv.FormatUint(res.TotalSize, 10),
		"resumed_from":      strconv.FormatUint(res.ResumedFrom, 10),
		"status":            res.Status.String(),
	}
	if res.LocalPath != "" {
		params["local_path"] = res.LocalPath
	}
	if dig, ok := res.Digest.Get(); ok && dig.IsValid() {
		params["sha256"] = dig.String()
	}
	boundSpec, err := plan.BindPlanTarget(connPlan, nodeID, security.OperationBindingSpec{
		Capability: security.CapabilityKindOf[security.CapTransfer](),
		Tool:       "zmodem",
		Action:     action,
		Parameters: params,
	})
	if err != nil {
		return err
	}
	subBinding, err := security.NewOperationBinding(boundSpec)
	if err != nil {
		return err
	}
	reason := action + " " + domzmodem.DisplaySafeName(res.FileName)
	return auth.WithSubAudit(ctx, subBinding, reason, func(context.Context) error { return nil })
}

func elapsedSince(clk ports.Clock, start time.Time) time.Duration {
	if clk != nil {
		return max(clk.Since(start), 0)
	}
	return max(time.Since(start), 0)
}
