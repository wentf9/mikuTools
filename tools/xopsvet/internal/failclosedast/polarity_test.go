package failclosedast

import (
	"go/ast"
	"go/parser"
	"slices"
	"testing"

	"github.com/wentf9/xops-cli/tools/xopsvet/internal/vetutil"
)

func TestPolarityDualityAndMutualExclusion(t *testing.T) {
	sec := SecurityPolarityPolicy()
	enum := EnumPolarityPolicy()
	zero := PolarityPolicy{}

	cases := []struct {
		name     string
		secPerm  bool
		secFC    bool
		enumPerm bool
		enumFC   bool
	}{
		{name: "allowRequest", secPerm: true, enumPerm: true},
		{name: "allowOnError", secPerm: true, enumPerm: true},
		{name: "allowIfInvalid", secPerm: true, enumPerm: true},
		{name: "DecisionAllow", secPerm: true, enumPerm: true},
		{name: "NotAllowedOrAllow", secPerm: true, enumPerm: true},
		{name: "ErrNotAllowed", secFC: true, enumFC: true},
		{name: "VerdictNotAllowed", secFC: true, enumFC: true},
		{name: "newNotAllowedErr", secFC: true, enumFC: true},
		{name: "nonAllowed", secFC: true, enumFC: true},
		{name: "neverPermit", secFC: true, enumFC: true},
		{name: "withoutApproved", secFC: true, enumFC: true},
		{name: "noGrant", secFC: true, enumFC: true},
		{name: "DecisionDeny", secFC: true, enumFC: true},
		{name: "Disallowed", secFC: true, enumFC: true},
		{name: "Unapproved", secFC: true, enumFC: true},
		{name: "Halted", secFC: true, enumFC: true},
		{name: "Revoked", secFC: true, enumFC: true},
		{name: "Neutral"},
		{name: ""},
		{name: "_"},
		// Enum-only extra permissive & fail-closed vocabulary must not leak into security policy.
		{name: "SupportedDialect", enumPerm: true},
		{name: "RetryCommand", enumPerm: true},
		{name: "NotSupportedDialect", enumFC: true},
		{name: "NeverRetry", enumFC: true},
		{name: "IsUnsupportedPrivilegeDialect", enumFC: true},
		{name: "StopAction", enumFC: true},
		{name: "AbortExecution", enumFC: true},
		{name: "AbortedState", enumFC: true},
		{name: "LockedSession", enumFC: true},
		{name: "UncertainVerdict", enumFC: true},
		// Mixed enum permissive + fail-closed must stay conservatively permissive (strictly mutually exclusive).
		{name: "RetryOnAbort", enumPerm: true},
		{name: "NotSupportedOrSupported", enumPerm: true},
		{name: "AllowOnStop", secPerm: true, enumPerm: true},
	}

	for _, tc := range cases {
		assertPolicyIdent(t, "security", sec, tc.name, tc.secPerm, tc.secFC)
		assertPolicyIdent(t, "zero", zero, tc.name, tc.secPerm, tc.secFC)
		assertPolicyIdent(t, "enum", enum, tc.name, tc.enumPerm, tc.enumFC)
	}
}

func assertPolicyIdent(t *testing.T, label string, p PolarityPolicy, name string, wantPerm, wantFC bool) {
	t.Helper()
	gotPerm := p.IsPermissiveIdent(name)
	gotFC := p.IsFailClosedIdent(name)
	if gotPerm != wantPerm || gotFC != wantFC {
		t.Errorf("%s(%q): got (permissive=%v, failClosed=%v), want (%v, %v)",
			label, name, gotPerm, gotFC, wantPerm, wantFC)
	}
	if gotPerm && gotFC {
		t.Errorf("%s(%q): permissive and failClosed must be mutually exclusive", label, name)
	}
}

func TestPolarityTokenSetsDisjoint(t *testing.T) {
	basePerm := []string{
		"allow", "allowed", "permit", "permitted", "grant", "granted", "approve", "approved",
	}
	baseFC := []string{
		"deny", "denied", "reject", "rejected", "invalid", "unknown",
		"fail", "failed", "err", "error", "forbid", "forbidden", "closed", "disabled",
		"disallow", "disallowed", "block", "blocked", "halt", "halted",
		"revoke", "revoked", "unset", "refuse", "refused",
		"unapproved", "unauthorized", "unpermitted",
	}
	negations := []string{"not", "no", "never", "without", "non"}

	sec := SecurityPolarityPolicy()
	enum := EnumPolarityPolicy()

	for _, tok := range basePerm {
		assertSingleNormalizedToken(t, tok)
		if !isBasePermissiveToken(tok) || isBaseFailClosedToken(tok) || vetutil.IsNegationToken(tok) {
			t.Errorf("base permissive token %q violates set membership/disjointness", tok)
		}
		assertPolicyIdent(t, "security", sec, tok, true, false)
		assertPolicyIdent(t, "enum", enum, tok, true, false)
	}
	for _, tok := range baseFC {
		assertSingleNormalizedToken(t, tok)
		if !isBaseFailClosedToken(tok) || isBasePermissiveToken(tok) || vetutil.IsNegationToken(tok) {
			t.Errorf("base fail-closed token %q violates set membership/disjointness", tok)
		}
		assertPolicyIdent(t, "security", sec, tok, false, true)
		assertPolicyIdent(t, "enum", enum, tok, false, true)
	}
	for _, tok := range enum.extraPermissive {
		assertSingleNormalizedToken(t, tok)
		if isBasePermissiveToken(tok) || isBaseFailClosedToken(tok) || slices.Contains(enum.extraFailClosed, tok) || vetutil.IsNegationToken(tok) {
			t.Errorf("enum extra permissive token %q overlaps another token set", tok)
		}
		assertPolicyIdent(t, "security", sec, tok, false, false)
		assertPolicyIdent(t, "enum", enum, tok, true, false)
	}
	for _, tok := range enum.extraFailClosed {
		assertSingleNormalizedToken(t, tok)
		if isBasePermissiveToken(tok) || isBaseFailClosedToken(tok) || slices.Contains(enum.extraPermissive, tok) || vetutil.IsNegationToken(tok) {
			t.Errorf("enum extra fail-closed token %q overlaps another token set", tok)
		}
		assertPolicyIdent(t, "security", sec, tok, false, false)
		assertPolicyIdent(t, "enum", enum, tok, false, true)
	}
	for _, tok := range negations {
		assertSingleNormalizedToken(t, tok)
		if !vetutil.IsNegationToken(tok) {
			t.Errorf("expected %q to be a negation token", tok)
		}
		assertPolicyIdent(t, "security", sec, tok, false, false)
		assertPolicyIdent(t, "enum", enum, tok, false, false)
	}
}

func assertSingleNormalizedToken(t *testing.T, tok string) {
	t.Helper()
	got := vetutil.SplitIdentTokens(tok)
	if len(got) != 1 || got[0] != tok {
		t.Errorf("token %q does not round-trip as single normalized token: %v", tok, got)
	}
}

func TestRightmostIdent(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{expr: `Allow`, want: "Allow"},
		{expr: `pkg.VerdictAllow`, want: "VerdictAllow"},
		{expr: `a.b.VerdictDeny`, want: "VerdictDeny"},
		{expr: `(Allow)`, want: "Allow"},
		{expr: `&DecisionAllow{}`, want: "DecisionAllow"},
		{expr: `(&pkg.DecisionAllow{})`, want: "DecisionAllow"},
		{expr: `&(DecisionAllow{})`, want: "DecisionAllow"},
		{expr: `pkg.AllowFn(1)`, want: "AllowFn"},
		{expr: `GenericAllow[int](1)`, want: "GenericAllow"},
		{expr: `GenericAllow[int, string](1)`, want: "GenericAllow"},
		{expr: `arr[0]`, want: "arr"},
		// Must not unwrap *ast.StarExpr (pointer dereference or pointer type conversion).
		{expr: `*DecisionAllow`, want: ""},
		{expr: `(*DecisionAllow)(x)`, want: ""},
		// Non-address-of unary ops, FuncLit calls, and basic literals yield nil.
		{expr: `!allowed`, want: ""},
		{expr: `func() bool { return true }()`, want: ""},
		{expr: `42`, want: ""},
	}
	for _, tc := range cases {
		parsed, err := parser.ParseExpr(tc.expr)
		if err != nil {
			t.Fatalf("ParseExpr(%q): %v", tc.expr, err)
		}
		got := RightmostIdent(parsed)
		gotName := ""
		if got != nil {
			gotName = got.Name
		}
		if gotName != tc.want {
			t.Errorf("RightmostIdent(%s) = %q, want %q", tc.expr, gotName, tc.want)
		}
	}

	// Untyped nested composite literal (e.Type == nil) must return nil safely.
	sliceExpr, err := parser.ParseExpr(`[]Decision{{Allowed: true}}`)
	if err != nil {
		t.Fatalf("ParseExpr nested composite lit: %v", err)
	}
	nestedLit := sliceExpr.(*ast.CompositeLit).Elts[0].(*ast.CompositeLit)
	if nestedLit.Type != nil {
		t.Fatalf("expected untyped nested composite lit, got Type=%v", nestedLit.Type)
	}
	if got := RightmostIdent(nestedLit); got != nil {
		t.Fatalf("RightmostIdent(untyped composite lit) = %v, want nil", got)
	}
	if got := RightmostIdent(nil); got != nil {
		t.Fatalf("RightmostIdent(nil) = %v, want nil", got)
	}
}
