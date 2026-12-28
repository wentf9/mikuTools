package failclosedast

import (
	"go/ast"
	"go/token"
	"slices"

	"github.com/wentf9/xops-cli/tools/xopsvet/internal/vetutil"
)

// PolarityPolicy configures additional permissive and fail-closed identifier
// tokens layered on top of the shared base security vocabulary.
type PolarityPolicy struct {
	extraPermissive []string
	extraFailClosed []string
}

// SecurityPolarityPolicy returns the base security polarity policy used for
// sealed security decision default-branch checks.
func SecurityPolarityPolicy() PolarityPolicy {
	return PolarityPolicy{}
}

// EnumPolarityPolicy returns the fail-closed enum polarity policy, extending
// the base security vocabulary with enum predicate and stop-action tokens.
func EnumPolarityPolicy() PolarityPolicy {
	return PolarityPolicy{
		extraPermissive: []string{"supported", "retry"},
		extraFailClosed: []string{"unsupported", "stop", "abort", "aborted", "locked", "uncertain"},
	}
}

// IsPermissiveIdent reports whether name contains an unnegated permissive token
// under p.
func (p PolarityPolicy) IsPermissiveIdent(name string) bool {
	return p.hasUnnegatedPermissive(vetutil.SplitIdentTokens(name))
}

// IsFailClosedIdent reports whether name has fail-closed polarity under p.
// It is strictly mutually exclusive with IsPermissiveIdent for every name.
func (p PolarityPolicy) IsFailClosedIdent(name string) bool {
	tokens := vetutil.SplitIdentTokens(name)
	if p.hasUnnegatedPermissive(tokens) {
		return false
	}
	for i, tok := range tokens {
		if p.isFailClosedToken(tok) || (p.isPermissiveToken(tok) && vetutil.HasPrecedingNegation(tokens, i)) {
			return true
		}
	}
	return false
}

func (p PolarityPolicy) hasUnnegatedPermissive(tokens []string) bool {
	for i, tok := range tokens {
		if p.isPermissiveToken(tok) && !vetutil.HasPrecedingNegation(tokens, i) {
			return true
		}
	}
	return false
}

func (p PolarityPolicy) isPermissiveToken(tok string) bool {
	return isBasePermissiveToken(tok) || slices.Contains(p.extraPermissive, tok)
}

func (p PolarityPolicy) isFailClosedToken(tok string) bool {
	return isBaseFailClosedToken(tok) || slices.Contains(p.extraFailClosed, tok)
}

func isBasePermissiveToken(tok string) bool {
	switch tok {
	case "allow", "allowed", "permit", "permitted", "grant", "granted", "approve", "approved":
		return true
	default:
		return false
	}
}

func isBaseFailClosedToken(tok string) bool {
	switch tok {
	case "deny", "denied", "reject", "rejected", "invalid", "unknown",
		"fail", "failed", "err", "error", "forbid", "forbidden", "closed", "disabled",
		"disallow", "disallowed", "block", "blocked", "halt", "halted",
		"revoke", "revoked", "unset", "refuse", "refused",
		"unapproved", "unauthorized", "unpermitted":
		return true
	default:
		return false
	}
}

// RightmostIdent extracts the rightmost identifier from an expression chain
// (unwrapping parentheses, address-of, composite literal types, calls, and
// index expressions) without unwrapping *ast.StarExpr.
func RightmostIdent(expr ast.Expr) *ast.Ident {
	switch e := unwrapExprChain(expr).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	default:
		return nil
	}
}

func unwrapExprChain(expr ast.Expr) ast.Expr {
	if expr == nil {
		return nil
	}
	for cur := ast.Unparen(expr); cur != nil; {
		switch e := cur.(type) {
		case *ast.UnaryExpr:
			if e.Op != token.AND || e.X == nil {
				return cur
			}
			cur = ast.Unparen(e.X)
		case *ast.CompositeLit:
			if e.Type == nil {
				return cur
			}
			cur = ast.Unparen(e.Type)
		case *ast.CallExpr:
			cur = ast.Unparen(e.Fun)
		case *ast.IndexExpr:
			cur = ast.Unparen(e.X)
		case *ast.IndexListExpr:
			cur = ast.Unparen(e.X)
		default:
			return cur
		}
	}
	return nil
}
