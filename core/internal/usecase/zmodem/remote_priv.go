package zmodem

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/cmdbind"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/privpass"
	"github.com/wentf9/xops-cli/core/internal/usecase/internal/privprobe"
	"github.com/wentf9/xops-cli/core/ports"
)

type resolvedRemotePriv struct {
	active         bool
	isAuto         bool
	method         ports.PrivilegeMethod
	methodLabel    string
	nonInteractive bool
	targetUser     algebraic.Option[option.Username]
	passwordRef    algebraic.Option[secret.Ref]
	promptMode     ports.PrivilegePromptMode
	timeout        algebraic.Option[algebraic.Duration]
	promptPattern  algebraic.Option[string]
	streamPort     ports.PrivilegedStreamPort
}

func (s *Service) resolveRemotePrivilege(priv PrivilegeOptions) (resolvedRemotePriv, error) {
	if !priv.PromptMode.IsZero() && !priv.PromptMode.IsValid() {
		return resolvedRemotePriv{}, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "privilege.prompt_mode"))
	}
	pol, hasPol := priv.Policy.Get()
	if !hasPol && priv.UseNodeDefault {
		autoPol, err := inventory.NewPrivilegePolicy(inventory.PrivilegePolicySpec{Method: inventory.PrivilegePolicyAuto})
		if err != nil {
			return resolvedRemotePriv{}, err
		}
		pol, hasPol = autoPol, true
	}
	if !hasPol || (pol.IsValid() && pol.Method() == inventory.PrivilegePolicyNone) {
		if priv.TargetUser.IsSome() || priv.PasswordRef.IsSome() || priv.PromptMode == ports.PrivilegePromptForce || priv.Timeout.IsSome() {
			return resolvedRemotePriv{}, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldRequired, domi18n.Str("field", "privilege.policy"))
		}
		return resolvedRemotePriv{}, nil
	}
	if err := validateActiveRemotePrivFields(priv, pol); err != nil {
		return resolvedRemotePriv{}, err
	}
	streamPort, err := s.validateRemotePrivPorts(priv, pol.NonInteractive())
	if err != nil {
		return resolvedRemotePriv{}, err
	}
	method, isAuto, err := mapPrivPolicyKind(pol.Method())
	if err != nil {
		return resolvedRemotePriv{}, err
	}
	label := method.String()
	if isAuto {
		label = "auto"
	}
	return resolvedRemotePriv{
		active:         true,
		isAuto:         isAuto,
		method:         method,
		methodLabel:    label,
		nonInteractive: pol.NonInteractive(),
		targetUser:     priv.TargetUser,
		passwordRef:    priv.PasswordRef,
		promptMode:     priv.PromptMode.Effective(),
		timeout:        priv.Timeout,
		promptPattern:  pol.PromptPattern(),
		streamPort:     streamPort,
	}, nil
}

func validateActiveRemotePrivFields(priv PrivilegeOptions, pol inventory.PrivilegePolicy) error {
	if !pol.IsValid() {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "privilege.policy"))
	}
	if u, ok := priv.TargetUser.Get(); ok && !u.IsValid() {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "privilege.target_user"))
	}
	if d, ok := priv.Timeout.Get(); ok && !d.IsPositive() {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldPositive, domi18n.Str("field", "privilege.timeout"))
	}
	ref, hasRef := priv.PasswordRef.Get()
	forcePrompt := priv.PromptMode == ports.PrivilegePromptForce
	if (hasRef && !ref.IsValid()) || (hasRef && forcePrompt) || (forcePrompt && pol.NonInteractive()) {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "privilege.password_source"))
	}
	return nil
}

func (s *Service) validateRemotePrivPorts(priv PrivilegeOptions, nonInteractive bool) (ports.PrivilegedStreamPort, error) {
	streamPort, ok := s.escalator.(ports.PrivilegedStreamPort)
	if s.escalator == nil || !ok {
		return nil, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "PrivilegedStreamPort"))
	}
	if nonInteractive {
		return streamPort, nil
	}
	hasRef := priv.PasswordRef.IsSome()
	if hasRef && s.vault == nil {
		return nil, domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "SecretVault"))
	}
	if !hasRef && priv.PromptMode == ports.PrivilegePromptForce && (s.interaction == nil || !s.interaction.CanInteract()) {
		return nil, domi18n.EF(ports.ErrInteractionUnavailable, domi18n.KeyCommonMissingDep, domi18n.Str("component", "InteractionPort"))
	}
	return streamPort, nil
}

func mapPrivPolicyKind(kind inventory.PrivilegePolicyKind) (ports.PrivilegeMethod, bool, error) {
	switch kind {
	case inventory.PrivilegePolicySudo:
		return ports.PrivilegeMethodSudo, false, nil
	case inventory.PrivilegePolicySu:
		return ports.PrivilegeMethodSu, false, nil
	case inventory.PrivilegePolicyDoas:
		return ports.PrivilegeMethodDoas, false, nil
	case inventory.PrivilegePolicyAuto:
		return ports.PrivilegeMethodSudo, true, nil
	default:
		return ports.PrivilegeMethodInvalid, false, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "privilege.policy"))
	}
}

//xops:syncclosure
func (s *Service) runPrivilegedRemoteCommandStream(
	ctx context.Context,
	connPlan plan.SealedConnectionPlan,
	targetHop plan.HopSpec,
	nodeID string,
	cmdPlan execution.CommandPlan,
	usePTY bool,
	term string,
	priv resolvedRemotePriv,
	protoFn func(ctx context.Context, r ports.ContextReader, w io.Writer) error,
) (string, error) {
	var verifiedCB privpass.VerifiedSecretCallback
	if s.verifiedPrivilegeHook != nil {
		verifiedCB = func(cbCtx context.Context, method ports.PrivilegeMethod, box *secret.SecretBox) error {
			return s.verifiedPrivilegeHook.OnVerifiedPrivilegeSecret(cbCtx, nodeID, method, priv.targetUser, box)
		}
	}
	spec := privpass.Spec{
		Sources: privpass.CredentialSources{
			RequestRef: priv.passwordRef,
			PromptMode: priv.promptMode,
			TargetHop:  targetHop,
		},
		NonInteractive:     priv.nonInteractive,
		AllowLoginFallback: priv.isAuto || privpass.MethodAllowsLoginFallback(priv.method),
		MethodLabel:        priv.methodLabel,
		NodeID:             nodeID,
		Vault:              s.vault,
		Interaction:        s.interaction,
		OnVerifiedSecret:   verifiedCB,
	}
	execRes := privpass.Execute[string](ctx, spec, func(passBox *secret.SecretBox, in privpass.AttemptInput) privpass.AttemptResult[string] {
		return s.attemptPrivilegedStream(ctx, connPlan, cmdPlan, usePTY, term, priv, passBox, in, protoFn)
	})
	return execRes.Value, execRes.Err
}

//xops:syncclosure
func (s *Service) attemptPrivilegedStream(
	ctx context.Context,
	connPlan plan.SealedConnectionPlan,
	cmdPlan execution.CommandPlan,
	usePTY bool,
	term string,
	priv resolvedRemotePriv,
	//xops:borrowed
	passBox *secret.SecretBox,
	in privpass.AttemptInput,
	protoFn func(ctx context.Context, r ports.ContextReader, w io.Writer) error,
) privpass.AttemptResult[string] {
	var (
		stderrText   string
		enteredProto bool
		actualMethod = priv.method
	)
	leaseErr := s.pool.WithLease(ctx, connPlan, func(leaseCtx context.Context, lease *pool.Lease) error {
		method, dialect, err := s.materializePrivMethod(leaseCtx, lease, priv)
		if err != nil {
			return err
		}
		actualMethod = method
		streamReq, err := ports.NewPrivilegeStreamRequest(ports.PrivilegeStreamRequestSpec{
			Method:         method,
			Mode:           ports.PrivilegeStreamModeCommand,
			TargetUser:     priv.targetUser,
			NonInteractive: priv.nonInteractive,
			Timeout:        priv.timeout,
			PromptPattern:  priv.promptPattern,
			Command:        algebraic.Some(cmdPlan),
			OuterDialect:   dialect,
		})
		if err != nil {
			return domi18n.WrapSentinel(ErrInvalidRequest, err)
		}
		execStreams, err := s.buildRemoteExecStreams(usePTY, term)
		if err != nil {
			return err
		}
		execStreams.OnPrivilegeReady = privpass.BindOnReady(in, method)
		var effBox *secret.SecretBox
		if !priv.nonInteractive && privpass.ShouldUseBoxForMethod(method, in.LoginFallbackOnly) {
			effBox = passBox
		}
		owned, err := priv.streamPort.OpenPrivilegedStream(leaseCtx, lease, streamReq, effBox, execStreams)
		if err != nil {
			return err
		}
		var closeOnce sync.Once
		closeStream := func() { closeOnce.Do(func() { _ = owned.Close() }) }
		defer closeStream()

		enteredProto = true
		var driveErr error
		stderrText, driveErr = s.driveRemotePipes(leaseCtx, owned.Stdin(), owned.Stdout(), owned.Stderr(), closeStream, owned.Wait, protoFn)
		return driveErr
	})
	return privpass.AttemptResult[string]{
		Value:        stderrText,
		ProbedMethod: actualMethod,
		Unretryable:  enteredProto,
		Err:          leaseErr,
	}
}

func (s *Service) materializePrivMethod(
	ctx context.Context,
	//xops:borrowed
	opener ports.SessionOpener,
	priv resolvedRemotePriv,
) (ports.PrivilegeMethod, execution.LaunchDialect, error) {
	if priv.isAuto {
		return privprobe.ProbeShellAuto(ctx, s.shellProbe, opener, execution.DialectUnknown, ErrInvalidRequest, ErrInvalidRequest)
	}
	dialect := execution.DialectUnknown
	if s.shellProbe != nil {
		probed, err := cmdbind.ProbePrivilegeOuterDialect(ctx, s.shellProbe, opener, ErrInvalidRequest, ErrInvalidRequest)
		if err != nil {
			return ports.PrivilegeMethodInvalid, execution.DialectUnknown, err
		}
		dialect = probed
	}
	return priv.method, dialect, nil
}

func validateRemotePlanAndRisk(
	connPlan plan.SealedConnectionPlan,
	nodeID string,
	riskOpt algebraic.Option[security.RiskLevel],
) (plan.HopSpec, string, error) {
	hop, ok := connPlan.Target()
	if !connPlan.IsValid() || !ok || !hop.IsValid() {
		return algebraic.Zero[plan.HopSpec](), "", domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "plan"))
	}
	if r, hasR := riskOpt.Get(); hasR && !r.IsValid() {
		return algebraic.Zero[plan.HopSpec](), "", domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "risk"))
	}
	resolvedNode := strings.TrimSpace(nodeID)
	if resolvedNode == "" {
		resolvedNode = hop.NodeID()
	}
	return hop, resolvedNode, nil
}

func validateLocalFilesSyntax(files []pathalg.LocalSourcePath, policy pathalg.SymlinkPolicy, maxFiles uint32) error {
	if len(files) == 0 {
		return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldEmpty, domi18n.Str("field", "local_files"))
	}
	if uint32(len(files)) > maxFiles {
		return domi18n.EF(
			domzmodem.ErrLimitExceeded,
			domi18n.KeyCommonCountLimit,
			domi18n.Str("kind", "zmodem_files"),
			domi18n.Int("count", len(files)),
			domi18n.Int("limit", int(maxFiles)),
		)
	}
	if !policy.AllowsOperatorRead() {
		return domi18n.WrapSentinel(
			ports.ErrSymlinkRejected,
			domi18n.E(domi18n.KeyCommonFieldInvalid, domi18n.Str("field", "symlink_policy"), domi18n.Str("value", policy.String())),
		)
	}
	for i, f := range files {
		if !f.IsValid() {
			return domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonIndexInvalid, domi18n.Str("field", "local_files"), domi18n.Int("index", i))
		}
	}
	return nil
}

func resolveDownloadDir(reqDir, cfgDir algebraic.Option[pathalg.LocalDir]) (pathalg.LocalDir, error) {
	if d, ok := reqDir.Get(); ok {
		if !d.IsValid() {
			return algebraic.Zero[pathalg.LocalDir](), domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "local_dir"))
		}
		return d, nil
	}
	if d, ok := cfgDir.Get(); ok && d.IsValid() {
		return d, nil
	}
	return algebraic.Zero[pathalg.LocalDir](), domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldRequired, domi18n.Str("field", "local_dir"))
}

func validateCustomRemoteCmd(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > pathalg.MaxRemotePathBytes || security.HasForbiddenStrictText(trimmed) {
		return "", domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonInvalidTextChars, domi18n.Str("field", "remote_cmd"))
	}
	return trimmed, nil
}

func buildRemoteSendCommand(
	customCmd string,
	remoteDir algebraic.Option[pathalg.RemotePath],
	escapeCtrl bool,
	overwrite bool,
) (string, error) {
	baseCmd, err := validateCustomRemoteCmd(customCmd)
	if err != nil {
		return "", err
	}
	isCustom := baseCmd != ""
	if !isCustom {
		parts := []string{"rz"}
		if escapeCtrl {
			parts = append(parts, "-e")
		}
		if overwrite {
			parts = append(parts, "-y")
		}
		baseCmd = strings.Join(parts, " ")
	}
	return wrapRemoteDirCommand(remoteDir, baseCmd, isCustom)
}

func buildRemoteRecvCommand(
	customCmd string,
	remoteDir algebraic.Option[pathalg.RemotePath],
	remoteFiles []pathalg.RemotePath,
	escapeCtrl bool,
) (string, []string, error) {
	baseCmd, err := validateCustomRemoteCmd(customCmd)
	if err != nil {
		return "", nil, err
	}
	isCustom := baseCmd != ""
	if len(remoteFiles) == 0 && !isCustom {
		return "", nil, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldEmpty, domi18n.Str("field", "remote_files"))
	}
	var quotedFiles []string
	var paths []string
	for i, f := range remoteFiles {
		if !f.IsValid() {
			return "", nil, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonIndexInvalid, domi18n.Str("field", "remote_files"), domi18n.Int("index", i))
		}
		q, qErr := execution.QuotePOSIX(f.String())
		if qErr != nil {
			return "", nil, domi18n.WrapSentinel(ErrInvalidRequest, qErr)
		}
		quotedFiles = append(quotedFiles, q)
		paths = append(paths, f.String())
	}
	if !isCustom {
		if escapeCtrl {
			baseCmd = "sz -e -- " + strings.Join(quotedFiles, " ")
		} else {
			baseCmd = "sz -- " + strings.Join(quotedFiles, " ")
		}
	} else if len(quotedFiles) > 0 {
		baseCmd = baseCmd + " -- " + strings.Join(quotedFiles, " ")
	}
	cmd, err := wrapRemoteDirCommand(remoteDir, baseCmd, isCustom)
	if err != nil {
		return "", nil, err
	}
	if len(paths) == 0 {
		if dir, ok := remoteDir.Get(); ok {
			paths = []string{dir.String()}
		}
	}
	return cmd, paths, nil
}

func wrapRemoteDirCommand(remoteDir algebraic.Option[pathalg.RemotePath], baseCmd string, groupCmd bool) (string, error) {
	dir, ok := remoteDir.Get()
	if !ok {
		return baseCmd, nil
	}
	if !dir.IsValid() {
		return "", domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "remote_dir"))
	}
	quoted, err := execution.QuotePOSIX(dir.String())
	if err != nil {
		return "", domi18n.WrapSentinel(ErrInvalidRequest, err)
	}
	if groupCmd {
		return "cd -- " + quoted + " && { " + baseCmd + "; }", nil
	}
	return "cd -- " + quoted + " && " + baseCmd, nil
}

func buildRemoteCommandPlan(remoteCmd string, usePTY bool) (execution.CommandPlan, error) {
	cp, err := execution.NewCommandPlan(execution.CommandPlanSpec{
		Kind:    execution.PlanKindCommand,
		Profile: execution.DefaultServerLaunchProfile(),
		Command: remoteCmd,
		PTY:     usePTY,
	})
	if err != nil {
		return algebraic.Zero[execution.CommandPlan](), domi18n.WrapSentinel(ErrInvalidRequest, err)
	}
	return cp, nil
}

func appendPrivParams(params map[string]string, priv PrivilegeOptions) {
	if !priv.IsActive() {
		return
	}
	if pol, ok := priv.Policy.Get(); ok && pol.IsValid() {
		params["privilege_method"] = pol.Method().String()
		params["privilege_non_interactive"] = strconv.FormatBool(pol.NonInteractive())
	} else if priv.UseNodeDefault {
		params["privilege_method"] = inventory.PrivilegePolicyAuto.String()
		params["privilege_non_interactive"] = "false"
	}
	if u, ok := priv.TargetUser.Get(); ok && u.IsValid() {
		params["privilege_target_user"] = u.String()
	}
	params["privilege_prompt_mode"] = priv.PromptMode.BindingString()
}
