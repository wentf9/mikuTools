package vetutil

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"

	"golang.org/x/tools/go/analysis"
)

// EnclosingFunc returns the innermost enclosing *ast.FuncDecl or *ast.FuncLit
// containing target (never matching target itself), along with its name and
// type signature.
func EnclosingFunc(pass *analysis.Pass, target ast.Node) (fn ast.Node, name string, sig *types.Signature) {
	if pass == nil || isNilASTNode(target) || !target.Pos().IsValid() || pass.TypesInfo == nil {
		return nil, "", nil
	}
	enclosing := findEnclosingFuncNode(pass.Files, target)
	switch f := enclosing.(type) {
	case *ast.FuncDecl:
		if f.Name == nil {
			return enclosing, "", nil
		}
		if obj := pass.TypesInfo.Defs[f.Name]; obj != nil {
			sig, _ = obj.Type().(*types.Signature)
		}
		return enclosing, f.Name.Name, sig
	case *ast.FuncLit:
		sig, _ = pass.TypesInfo.TypeOf(f).(*types.Signature)
		return enclosing, "", sig
	default:
		return nil, "", nil
	}
}

func findEnclosingFuncNode(files []*ast.File, target ast.Node) ast.Node {
	targetPos := target.Pos()
	var enclosing ast.Node
	for _, file := range files {
		if file == nil || targetPos < file.Pos() || targetPos >= file.End() {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if isNilASTNode(n) || n == target || targetPos < n.Pos() || targetPos >= n.End() {
				return false
			}
			switch n.(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				enclosing = n
			}
			return true
		})
	}
	return enclosing
}

func isNilASTNode(n ast.Node) bool {
	if n == nil {
		return true
	}
	rv := reflect.ValueOf(n)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// ResolveLHSVar resolves the non-blank identifier at lhs[idx] to its *types.Var
// using info.ObjectOf, handling assignments, new := declarations, and redeclared
// variables in multi-variable := statements uniformly.
func ResolveLHSVar(info *types.Info, lhs []ast.Expr, idx int) *types.Var {
	if info == nil || idx < 0 || idx >= len(lhs) || lhs[idx] == nil {
		return nil
	}
	id, ok := ast.Unparen(lhs[idx]).(*ast.Ident)
	if !ok || id == nil || id.Name == "_" {
		return nil
	}
	v, _ := info.ObjectOf(id).(*types.Var)
	return v
}

// IsTypeExpr reports whether expr denotes a type expression in info.
func IsTypeExpr(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	if tv, ok := info.Types[expr]; ok && tv.IsType() {
		return true
	}
	if unwrapped := ast.Unparen(expr); unwrapped != nil && unwrapped != expr {
		tv, ok := info.Types[unwrapped]
		return ok && tv.IsType()
	}
	return false
}

// IsBoolConstExpr reports whether expr is a boolean constant whose value equals want.
func IsBoolConstExpr(info *types.Info, expr ast.Expr, want bool) bool {
	if info == nil || expr == nil {
		return false
	}
	if tv, ok := info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.Bool {
		return constant.BoolVal(tv.Value) == want
	}
	unwrapped := ast.Unparen(expr)
	if unwrapped == nil {
		return false
	}
	if unwrapped != expr {
		if tv, ok := info.Types[unwrapped]; ok && tv.Value != nil && tv.Value.Kind() == constant.Bool {
			return constant.BoolVal(tv.Value) == want
		}
	}
	id, ok := unwrapped.(*ast.Ident)
	if !ok || id == nil {
		return false
	}
	c, ok := info.Uses[id].(*types.Const)
	return ok && c != nil && c.Val() != nil && c.Val().Kind() == constant.Bool && constant.BoolVal(c.Val()) == want
}

// UnwrapCompositeLit strips outer parentheses and at most one address-of operator
// to return the underlying composite literal, or nil if expr is not one.
func UnwrapCompositeLit(expr ast.Expr) *ast.CompositeLit {
	if expr == nil {
		return nil
	}
	cur := ast.Unparen(expr)
	if u, ok := cur.(*ast.UnaryExpr); ok && u != nil && u.Op == token.AND && u.X != nil {
		cur = ast.Unparen(u.X)
	}
	lit, _ := cur.(*ast.CompositeLit)
	return lit
}

// UnwrapSingleTypeConversion unwraps a single-argument non-variadic type conversion
// expression and returns its argument expression.
func UnwrapSingleTypeConversion(info *types.Info, expr ast.Expr) (ast.Expr, bool) {
	if info == nil || expr == nil {
		return nil, false
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || call == nil || len(call.Args) != 1 || call.Args[0] == nil || call.Ellipsis.IsValid() || !IsTypeExpr(info, call.Fun) {
		return nil, false
	}
	return call.Args[0], true
}

// UnwrapNewBuiltinArg unwraps a call to the predeclared builtin new(T) or new(expr)
// and returns its sole argument expression.
func UnwrapNewBuiltinArg(info *types.Info, expr ast.Expr) (ast.Expr, bool) {
	if info == nil || expr == nil {
		return nil, false
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || call == nil || len(call.Args) != 1 || call.Args[0] == nil || call.Ellipsis.IsValid() {
		return nil, false
	}
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || id == nil {
		return nil, false
	}
	b, isBuiltin := info.Uses[id].(*types.Builtin)
	if !isBuiltin || b == nil || b.Name() != "new" {
		return nil, false
	}
	return call.Args[0], true
}

// IsDirectNilIdent reports whether expr is a direct reference to the predeclared
// nil identifier (optionally parenthesized), without unwrapping type conversions.
func IsDirectNilIdent(info *types.Info, expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok || id == nil {
		return false
	}
	if info != nil {
		if obj := info.ObjectOf(id); obj != nil {
			_, isNil := obj.(*types.Nil)
			return isNil
		}
		if tv, ok := info.Types[id]; ok {
			b, isBasic := tv.Type.(*types.Basic)
			return isBasic && b != nil && b.Kind() == types.UntypedNil
		}
	}
	return id.Name == "nil"
}

// IsNilIdent reports whether expr is the predeclared nil identifier, optionally
// wrapped in parentheses or one or more single-argument type conversions.
func IsNilIdent(info *types.Info, expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	cur := ast.Unparen(expr)
	for {
		arg, ok := UnwrapSingleTypeConversion(info, cur)
		if !ok {
			break
		}
		cur = ast.Unparen(arg)
	}
	return IsDirectNilIdent(info, cur)
}
