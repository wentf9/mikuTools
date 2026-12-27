package privpass

import (
	"cmp"
	"context"
	"errors"
	"sync"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/ports"
)

type PromptGroup uint8

const (
	PromptGroupUnknown PromptGroup = iota
	PromptGroupUser
	PromptGroupTarget
)

func (g PromptGroup) String() string {
	switch g {
	case PromptGroupUser:
		return "user"
	case PromptGroupTarget:
		return "target"
	default:
		return "unknown"
	}
}

func PromptGroupForMethod(m ports.PrivilegeMethod) PromptGroup {
	switch m {
	case ports.PrivilegeMethodSudo, ports.PrivilegeMethodDoas:
		return PromptGroupUser
	case ports.PrivilegeMethodSu:
		return PromptGroupTarget
	default:
		return PromptGroupUnknown
	}
}

type CredentialSources struct {
	RequestRef algebraic.Option[secret.Ref]
	PromptMode ports.PrivilegePromptMode
	NodeRef    algebraic.Option[secret.Ref]
	TargetHop  plan.HopSpec
}

func (s CredentialSources) EffectiveRef() algebraic.Option[secret.Ref] {
	return ports.ResolveEffectivePrivilegePasswordRef(s.RequestRef, s.PromptMode, s.NodeRef)
}

func (s CredentialSources) EffectivePromptMode() ports.PrivilegePromptMode {
	return s.PromptMode.Effective()
}

type Spec struct {
	Sources            CredentialSources
	NonInteractive     bool
	AllowLoginFallback bool
	DeferPrompt        bool
	MethodLabel        string
	NodeID             string
	Vault              ports.SecretVault
	Interaction        ports.InteractionPort
	Entropy            ports.Entropy
	PromptGuard        *conc.CtxMutex
	OnVerifiedSecret   VerifiedSecretCallback
}

type AttemptInput struct {
	LoginFallbackOnly bool
	WillRetryOnAuth   bool
	OnPrivReady       func(method ports.PrivilegeMethod, secretSubmitted bool)
}

type AttemptResult[T any] struct {
	Value        T
	ProbedMethod ports.PrivilegeMethod
	Unretryable  bool
	Err          error
}

type ExecuteResult[T any] struct {
	Value            T
	Err              error
	ErrFromAttempt   bool
	NeedsPromptRetry bool
	MethodLabel      string
	RetryGroup       PromptGroup
}

func MethodAllowsLoginFallback(m ports.PrivilegeMethod) bool {
	return m == ports.PrivilegeMethodSudo || m == ports.PrivilegeMethodDoas
}

func PolicyAllowsLoginFallback(pol inventory.PrivilegePolicy) bool {
	if !pol.IsValid() {
		return false
	}
	return pol.Method().AllowsLoginPasswordFallback() || pol.Method() == inventory.PrivilegePolicyAuto
}

func ShouldUseBoxForMethod(method ports.PrivilegeMethod, loginFallbackOnly bool) bool {
	return !loginFallbackOnly || MethodAllowsLoginFallback(method)
}

func LoginFallbackRef(hop plan.HopSpec) algebraic.Option[secret.Ref] {
	if !hop.IsValid() {
		return algebraic.None[secret.Ref]()
	}
	return inventory.ExtractLoginPasswordRef(hop.Auth())
}

func IsPasswordRequired(err error) bool {
	return domi18n.HasErrorID(err, domi18n.KeyPrivPasswordRequired)
}

func IsAuthRejected(err error) bool {
	return domi18n.HasErrorID(err, domi18n.KeyPrivAuthRejected)
}

func CanPromptOnDemand(inter ports.InteractionPort, hop plan.HopSpec, nonInteractive bool, promptMode ports.PrivilegePromptMode) bool {
	if nonInteractive || promptMode.Effective() == ports.PrivilegePromptDeny || inter == nil || !inter.CanInteract() {
		return false
	}
	if hop.IsValid() && hop.Transport().BatchMode() {
		return false
	}
	return true
}

//xops:syncclosure
//xops:borrowed
func PromptSecret(
	ctx context.Context,
	inter ports.InteractionPort,
	methodLabel, nodeID string,
	fn func(box *secret.SecretBox) error,
) error {
	if ctx == nil {
		return domi18n.EF(ports.ErrNilContext, domi18n.KeyCommonNilContext)
	}
	if fn == nil {
		return domi18n.EF(ports.ErrNilCallback, domi18n.KeyCommonNilCallback)
	}
	if inter == nil || !inter.CanInteract() {
		return domi18n.EF(ports.ErrInteractionUnavailable, domi18n.KeyCommonMissingDep, domi18n.Str("component", "InteractionPort"))
	}
	label := methodLabel
	if label == "" {
		label = "privilege"
	}
	tMsg := domi18n.NewMessage(domi18n.KeyInteractPrivilegeTitle)
	bMsg := domi18n.NewMessage(domi18n.KeyInteractPrivilegeBody, domi18n.BoundStr("method", label), domi18n.BoundStr("node", nodeID))
	promptReq, err := ports.NewSecretPromptRequest(ports.SecretPromptRequestSpec{
		Title:        tMsg.Canonical(),
		Prompt:       bMsg.Canonical(),
		Subject:      nodeID,
		TitleMessage: algebraic.Some(tMsg),
		BodyMessage:  algebraic.Some(bMsg),
	})
	if err != nil {
		return err
	}
	return inter.PromptSecret(ctx, promptReq, func(box *secret.SecretBox) error {
		return fn(box)
	})
}

type attemptOutcome struct {
	probedMethod ports.PrivilegeMethod
	unretryable  bool
	err          error
}

type execOutcome struct {
	err              error
	errFromAttempt   bool
	needsPromptRetry bool
	methodLabel      string
	retryGroup       PromptGroup
}

//xops:syncclosure
func Execute[T any](
	ctx context.Context,
	spec Spec,
	attempt func(passBox *secret.SecretBox, in AttemptInput) AttemptResult[T],
) ExecuteResult[T] {
	var (
		val T
		raw execOutcome
	)
	if ctx == nil || attempt == nil {
		raw = executeCore(ctx, spec, nil)
	} else {
		raw = executeCore(ctx, spec, func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome {
			r := attempt(passBox, in)
			val = r.Value
			return attemptOutcome{
				probedMethod: r.ProbedMethod,
				unretryable:  r.Unretryable,
				err:          r.Err,
			}
		})
	}
	out := ExecuteResult[T]{
		Err:              raw.err,
		ErrFromAttempt:   raw.errFromAttempt,
		NeedsPromptRetry: raw.needsPromptRetry,
		MethodLabel:      raw.methodLabel,
		RetryGroup:       raw.retryGroup,
	}
	if raw.errFromAttempt {
		out.Value = val
	}
	return out
}

//xops:syncclosure
func executeCore(
	ctx context.Context,
	spec Spec,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	if ctx == nil {
		return execOutcome{methodLabel: spec.MethodLabel, err: domi18n.EF(ports.ErrNilContext, domi18n.KeyCommonNilContext)}
	}
	if attempt == nil {
		return execOutcome{methodLabel: spec.MethodLabel, err: domi18n.EF(ports.ErrNilCallback, domi18n.KeyCommonNilCallback)}
	}
	if spec.NonInteractive {
		res := attempt(nil, AttemptInput{})
		return attemptExecOutcome(resolveLabel(spec.MethodLabel, res.probedMethod), res.err)
	}
	if ref, hasExplicit := spec.Sources.EffectiveRef().Get(); hasExplicit {
		return executeWithExplicitRef(ctx, spec, ref, attempt)
	}
	if spec.Sources.EffectivePromptMode() == ports.PrivilegePromptForce {
		return executeWithForcePrompt(ctx, spec, attempt)
	}
	if spec.AllowLoginFallback && spec.Vault != nil {
		if loginRef, hasLogin := LoginFallbackRef(spec.Sources.TargetHop).Get(); hasLogin {
			return executeWithLoginFallback(ctx, spec, loginRef, attempt)
		}
	}
	return executeWithoutStaticSecret(ctx, spec, attempt)
}

func canImmediatePrompt(spec Spec) bool {
	return !spec.DeferPrompt && CanPromptOnDemand(spec.Interaction, spec.Sources.TargetHop, spec.NonInteractive, spec.Sources.PromptMode)
}

func attemptExecOutcome(label string, err error) execOutcome {
	return execOutcome{err: err, errFromAttempt: true, methodLabel: label}
}

func finishScopedAttempt(fallbackLabel string, entered bool, res attemptOutcome, outerErr error) execOutcome {
	label := resolveLabel(fallbackLabel, res.probedMethod)
	if !entered {
		return execOutcome{methodLabel: label, err: outerErr}
	}
	return attemptExecOutcome(label, cmp.Or(res.err, outerErr))
}

//xops:syncclosure
func executeWithExplicitRef(
	ctx context.Context,
	spec Spec,
	ref secret.Ref,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	if spec.Vault == nil {
		return execOutcome{
			methodLabel: spec.MethodLabel,
			err:         domi18n.EF(ports.ErrUnsupported, domi18n.KeyCommonMissingDep, domi18n.Str("component", "SecretVault")),
		}
	}
	var (
		entered bool
		res     attemptOutcome
	)
	vaultErr := spec.Vault.WithSecret(ctx, ref, func(box *secret.SecretBox) error {
		entered = true
		res = attempt(box, AttemptInput{})
		return res.err
	})
	return finishScopedAttempt(spec.MethodLabel, entered, res, vaultErr)
}

//xops:syncclosure
func executeWithLoginFallback(
	ctx context.Context,
	spec Spec,
	loginRef secret.Ref,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	var (
		entered bool
		res     attemptOutcome
	)
	in := AttemptInput{
		LoginFallbackOnly: true,
		WillRetryOnAuth:   canImmediatePrompt(spec),
	}
	vaultErr := spec.Vault.WithSecret(ctx, loginRef, func(box *secret.SecretBox) error {
		entered = true
		res = attempt(box, in)
		return res.err
	})
	if !entered {
		return handleLoginVaultUnavailable(ctx, spec, vaultErr, attempt)
	}
	label := resolveLabel(spec.MethodLabel, res.probedMethod)
	mergedErr := cmp.Or(res.err, vaultErr)
	if res.err != nil && !res.unretryable && (IsPasswordRequired(res.err) || IsAuthRejected(res.err)) {
		return maybePromptOrDefer(ctx, spec, label, res, attempt)
	}
	return attemptExecOutcome(label, mergedErr)
}

//xops:syncclosure
func handleLoginVaultUnavailable(
	ctx context.Context,
	spec Spec,
	vaultErr error,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	if !errors.Is(vaultErr, ports.ErrVaultLocked) && !errors.Is(vaultErr, ports.ErrSecretNotFound) {
		return execOutcome{methodLabel: spec.MethodLabel, err: vaultErr}
	}
	res := attempt(nil, AttemptInput{WillRetryOnAuth: canImmediatePrompt(spec)})
	label := resolveLabel(spec.MethodLabel, res.probedMethod)
	if res.err == nil || res.unretryable || !IsPasswordRequired(res.err) {
		return attemptExecOutcome(label, res.err)
	}
	if CanPromptOnDemand(spec.Interaction, spec.Sources.TargetHop, spec.NonInteractive, spec.Sources.PromptMode) {
		return maybePromptOrDefer(ctx, spec, label, res, attempt)
	}
	if !res.probedMethod.IsValid() || MethodAllowsLoginFallback(res.probedMethod) {
		return execOutcome{methodLabel: label, err: vaultErr}
	}
	return attemptExecOutcome(label, res.err)
}

//xops:syncclosure
func executeWithoutStaticSecret(
	ctx context.Context,
	spec Spec,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	res := attempt(nil, AttemptInput{WillRetryOnAuth: canImmediatePrompt(spec)})
	label := resolveLabel(spec.MethodLabel, res.probedMethod)
	if res.err == nil || res.unretryable || !IsPasswordRequired(res.err) {
		return attemptExecOutcome(label, res.err)
	}
	return maybePromptOrDefer(ctx, spec, label, res, attempt)
}

//xops:syncclosure
func maybePromptOrDefer(
	ctx context.Context,
	spec Spec,
	label string,
	res attemptOutcome,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	if !CanPromptOnDemand(spec.Interaction, spec.Sources.TargetHop, spec.NonInteractive, spec.Sources.PromptMode) {
		return attemptExecOutcome(label, res.err)
	}
	if spec.DeferPrompt {
		return execOutcome{
			err:              res.err,
			errFromAttempt:   true,
			needsPromptRetry: true,
			methodLabel:      label,
			retryGroup:       resolveRetryGroup(res.probedMethod, label),
		}
	}
	return executeWithPrompt(ctx, spec, label, attempt)
}

//xops:syncclosure
func executeWithForcePrompt(
	ctx context.Context,
	spec Spec,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	if !CanPromptOnDemand(spec.Interaction, spec.Sources.TargetHop, spec.NonInteractive, spec.Sources.PromptMode) {
		return execOutcome{
			err:         domi18n.EF(ports.ErrInteractionUnavailable, domi18n.KeyCommonMissingDep, domi18n.Str("component", "InteractionPort")),
			methodLabel: spec.MethodLabel,
		}
	}
	if spec.DeferPrompt {
		return execOutcome{
			err:              domi18n.EF(ports.ErrAuthFailed, domi18n.KeyPrivPasswordRequired),
			needsPromptRetry: true,
			methodLabel:      spec.MethodLabel,
			retryGroup:       resolveRetryGroup(ports.PrivilegeMethodInvalid, spec.MethodLabel),
		}
	}
	return executeWithPrompt(ctx, spec, spec.MethodLabel, attempt)
}

//xops:syncclosure
func executeWithPrompt(
	ctx context.Context,
	spec Spec,
	label string,
	attempt func(passBox *secret.SecretBox, in AttemptInput) attemptOutcome,
) execOutcome {
	var unlockOnce sync.Once
	unlock := func() {
		if spec.PromptGuard != nil {
			unlockOnce.Do(spec.PromptGuard.Unlock)
		}
	}
	if spec.PromptGuard != nil {
		if err := spec.PromptGuard.Lock(ctx); err != nil {
			return execOutcome{methodLabel: label, err: err}
		}
		defer unlock()
	}
	return runPromptedSealedAttempt(ctx, spec, label, unlock, attempt)
}

func resolveLabel(fallback string, probed ports.PrivilegeMethod) string {
	if probed.IsValid() {
		return probed.String()
	}
	return fallback
}

func resolveRetryGroup(probed ports.PrivilegeMethod, fallbackLabel string) PromptGroup {
	if probed.IsValid() {
		return PromptGroupForMethod(probed)
	}
	switch fallbackLabel {
	case ports.PrivilegeMethodSudo.String(), ports.PrivilegeMethodDoas.String():
		return PromptGroupUser
	case ports.PrivilegeMethodSu.String():
		return PromptGroupTarget
	default:
		return PromptGroupUnknown
	}
}
