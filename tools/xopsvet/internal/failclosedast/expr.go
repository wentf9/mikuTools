package failclosedast

import (
	"go/ast"
	"go/types"

	"github.com/wentf9/xops-cli/tools/xopsvet/internal/vetutil"
)

// EvalContext carries type information, polarity policy, tracked permissive
// variables, and an optional call evaluator hook for expression polarity checks.
type EvalContext struct {
	Info               *types.Info
	Policy             PolarityPolicy
	PermissiveVars     map[*types.Var]bool
	EvalPermissiveCall func(expr ast.Expr) (permissive bool, handled bool)
}

// IsPermissiveExpr reports whether expr represents a permissive (fail-open)
// value under ctx.
func IsPermissiveExpr(ctx EvalContext, expr ast.Expr) bool {
	if expr == nil || vetutil.IsNilIdent(ctx.Info, expr) || vetutil.IsBoolConstExpr(ctx.Info, expr, false) {
		return false
	}
	if vetutil.IsBoolConstExpr(ctx.Info, expr, true) || isPermissiveVarRef(ctx.Info, expr, ctx.PermissiveVars) {
		return true
	}
	if ctx.EvalPermissiveCall != nil {
		if permissive, handled := ctx.EvalPermissiveCall(expr); handled {
			return permissive
		}
	}
	if lit := vetutil.UnwrapCompositeLit(expr); lit != nil {
		return isCompositeLitPermissive(ctx, lit)
	}
	if newArg, ok := vetutil.UnwrapNewBuiltinArg(ctx.Info, expr); ok {
		return IsPermissiveExpr(ctx, newArg)
	}
	if convArg, ok := vetutil.UnwrapSingleTypeConversion(ctx.Info, expr); ok && IsPermissiveExpr(ctx, convArg) {
		return true
	}
	if isNonCallErrorValueExpr(ctx.Info, expr) || isAlwaysFailClosedErrorCall(ctx.Info, expr) {
		return false
	}
	id := RightmostIdent(expr)
	return id != nil && ctx.Policy.IsPermissiveIdent(id.Name)
}

func isPermissiveVarRef(info *types.Info, expr ast.Expr, permissiveVars map[*types.Var]bool) bool {
	if info == nil || expr == nil || len(permissiveVars) == 0 {
		return false
	}
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok || id == nil {
		return false
	}
	v, ok := info.Uses[id].(*types.Var)
	return ok && permissiveVars[v]
}

func isCompositeLitPermissive(ctx EvalContext, lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		if isCompositeEltPermissive(ctx, elt) {
			return true
		}
	}
	id := RightmostIdent(lit.Type)
	return lit.Type != nil && id != nil && ctx.Policy.IsPermissiveIdent(id.Name)
}

func isCompositeEltPermissive(ctx EvalContext, elt ast.Expr) bool {
	kv, ok := elt.(*ast.KeyValueExpr)
	if !ok {
		return IsPermissiveExpr(ctx, elt)
	}
	if keyID, ok := ast.Unparen(kv.Key).(*ast.Ident); ok && keyID != nil && ctx.Policy.IsFailClosedIdent(keyID.Name) {
		if IsUnwrappedBoolConst(ctx.Info, kv.Value, true) {
			return false
		}
		if IsUnwrappedBoolConst(ctx.Info, kv.Value, false) {
			return true
		}
	}
	return IsPermissiveExpr(ctx, kv.Value)
}

// IsFailClosedValueExpr reports whether expr represents an explicit fail-closed
// value under policy.
func IsFailClosedValueExpr(info *types.Info, policy PolarityPolicy, expr ast.Expr) bool {
	if expr == nil || vetutil.IsNilIdent(info, expr) {
		return false
	}
	if vetutil.IsBoolConstExpr(info, expr, false) || IsFailClosedErrorCall(info, policy, expr) {
		return true
	}
	if newArg, ok := vetutil.UnwrapNewBuiltinArg(info, expr); ok {
		return IsFailClosedValueExpr(info, policy, newArg)
	}
	if lit := vetutil.UnwrapCompositeLit(expr); lit != nil {
		return isCompositeLitFailClosed(info, policy, lit)
	}
	if convArg, ok := vetutil.UnwrapSingleTypeConversion(info, expr); ok {
		if id := RightmostIdent(expr); id != nil && policy.IsPermissiveIdent(id.Name) {
			return false
		}
		if IsFailClosedValueExpr(info, policy, convArg) {
			return true
		}
	}
	id := RightmostIdent(expr)
	return id != nil && policy.IsFailClosedIdent(id.Name)
}

func isCompositeLitFailClosed(info *types.Info, policy PolarityPolicy, lit *ast.CompositeLit) bool {
	if lit.Type != nil {
		if id := RightmostIdent(lit.Type); id != nil {
			if policy.IsPermissiveIdent(id.Name) {
				return false
			}
			if policy.IsFailClosedIdent(id.Name) {
				return true
			}
		}
	}
	for _, elt := range lit.Elts {
		if isCompositeEltFailClosed(info, policy, elt) {
			return true
		}
	}
	return false
}

func isCompositeEltFailClosed(info *types.Info, policy PolarityPolicy, elt ast.Expr) bool {
	kv, ok := elt.(*ast.KeyValueExpr)
	if !ok {
		return IsFailClosedValueExpr(info, policy, elt)
	}
	keyID, _ := ast.Unparen(kv.Key).(*ast.Ident)
	if IsUnwrappedBoolConst(info, kv.Value, true) {
		return keyID != nil && policy.IsFailClosedIdent(keyID.Name)
	}
	if IsUnwrappedBoolConst(info, kv.Value, false) {
		return keyID != nil && policy.IsPermissiveIdent(keyID.Name)
	}
	return IsFailClosedValueExpr(info, policy, kv.Value)
}

// IsUnwrappedBoolConst reports whether expr evaluates to boolean constant want
// after iteratively unwrapping parentheses, builtin new(...) calls, and
// single-argument type conversions.
func IsUnwrappedBoolConst(info *types.Info, expr ast.Expr, want bool) bool {
	if info == nil || expr == nil {
		return false
	}
	cur := ast.Unparen(expr)
	for cur != nil {
		if vetutil.IsBoolConstExpr(info, cur, want) {
			return true
		}
		if arg, ok := vetutil.UnwrapNewBuiltinArg(info, cur); ok {
			cur = ast.Unparen(arg)
			continue
		}
		if arg, ok := vetutil.UnwrapSingleTypeConversion(info, cur); ok {
			cur = ast.Unparen(arg)
			continue
		}
		return false
	}
	return false
}

// IsFailClosedErrorCall reports whether expr is a non-conversion, non-FuncLit
// call expression returning the error interface whose callee is not permissive.
func IsFailClosedErrorCall(info *types.Info, policy PolarityPolicy, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || call == nil || vetutil.IsTypeExpr(info, call.Fun) {
		return false
	}
	if _, isLit := ast.Unparen(call.Fun).(*ast.FuncLit); isLit {
		return false
	}
	tv, ok := info.Types[call]
	if !ok || !vetutil.IsErrorInterfaceType(tv.Type) {
		return false
	}
	id := RightmostIdent(call)
	return isAlwaysFailClosedErrorCall(info, call) || id == nil || !policy.IsPermissiveIdent(id.Name)
}

func isNonCallErrorValueExpr(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil || vetutil.IsNilIdent(info, expr) {
		return false
	}
	unwrapped := ast.Unparen(expr)
	if _, isCall := unwrapped.(*ast.CallExpr); isCall {
		return false
	}
	tv, ok := info.Types[unwrapped]
	return ok && tv.IsValue() && vetutil.ImplementsError(tv.Type)
}

func isAlwaysFailClosedErrorCall(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || call == nil {
		return false
	}
	obj := vetutil.ResolveCalledObject(info, call)
	return vetutil.IsPkgSymbol(obj, "errors", "New", "Join") || vetutil.IsPkgSymbol(obj, "fmt", "Errorf")
}

// ReturnsBareNilError reports whether results returns a nil error in any error
// result slot without returning an explicit fail-closed value in another slot.
func ReturnsBareNilError(info *types.Info, policy PolarityPolicy, sig *types.Signature, results []ast.Expr) bool {
	if sig == nil || sig.Results() == nil || sig.Results().Len() != len(results) {
		return false
	}
	hasNilErr, hasReject := false, false
	for i := range results {
		if vetutil.IsErrorInterfaceType(sig.Results().At(i).Type()) {
			hasNilErr = hasNilErr || vetutil.IsNilIdent(info, results[i])
		} else if IsFailClosedValueExpr(info, policy, results[i]) {
			hasReject = true
		}
	}
	return hasNilErr && !hasReject
}

// HasPermissiveNamedResult reports whether sig has any named result variable
// (excluding unnamed and blank "_" results) currently marked in permissiveVars.
func HasPermissiveNamedResult(sig *types.Signature, permissiveVars map[*types.Var]bool) bool {
	if sig == nil || sig.Results() == nil || len(permissiveVars) == 0 {
		return false
	}
	for rv := range sig.Results().Variables() {
		if rv != nil && rv.Name() != "" && rv.Name() != "_" && permissiveVars[rv] {
			return true
		}
	}
	return false
}
