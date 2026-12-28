package vetutil_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"github.com/wentf9/xops-cli/tools/xopsvet/internal/vetutil"
	"golang.org/x/tools/go/analysis"
)

func parseAndTypeCheck(t *testing.T, filename, src string) (*token.FileSet, *ast.File, *types.Info) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Instances:  make(map[*ast.Ident]types.Instance),
	}
	conf := types.Config{Importer: importer.Default()}
	if _, err := conf.Check("example.com/exprsample", fset, []*ast.File{file}, info); err != nil {
		t.Fatalf("type-check %s: %v", filename, err)
	}
	return fset, file, info
}

func collectSingleAssignRHS(t *testing.T, file *ast.File) map[string]ast.Expr {
	t.Helper()
	out := make(map[string]ast.Expr)
	ast.Inspect(file, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		id, ok := assign.Lhs[0].(*ast.Ident)
		if ok && id.Name != "_" {
			out[id.Name] = assign.Rhs[0]
		}
		return true
	})
	return out
}

func TestResolveLHSVar(t *testing.T) {
	src := `package exprsample
type box struct{ f int }
func sample(xs []int) (named bool) {
	a := 1
	a = 2
	a, b := 3, 4
	(a) = 5
	_, c := 6, 7
	var s box
	s.f = 8
	p := &a
	*p = 9
	for k := range xs {
		_ = k
	}
	named, tmp := true, 10
	_, _, _, _, _ = a, b, c, s, tmp
	return
}
`
	_, file, info := parseAndTypeCheck(t, "lhs.go", src)
	fn := file.Decls[1].(*ast.FuncDecl)
	body := fn.Body.List

	aDecl := body[0].(*ast.AssignStmt)
	aVar := vetutil.ResolveLHSVar(info, aDecl.Lhs, 0)
	if aVar == nil || aVar.Name() != "a" {
		t.Fatalf("new := decl: got %v, want var a", aVar)
	}

	aAssign := body[1].(*ast.AssignStmt)
	if got := vetutil.ResolveLHSVar(info, aAssign.Lhs, 0); got != aVar {
		t.Fatalf("= assign: got %v, want same *types.Var as a", got)
	}

	redecl := body[2].(*ast.AssignStmt)
	if got := vetutil.ResolveLHSVar(info, redecl.Lhs, 0); got != aVar {
		t.Fatalf("multi-var := redeclared existing var a: got %v, want %v", got, aVar)
	}
	if bVar := vetutil.ResolveLHSVar(info, redecl.Lhs, 1); bVar == nil || bVar.Name() != "b" {
		t.Fatalf("multi-var := new var b: got %v, want var b", bVar)
	}

	parenAssign := body[3].(*ast.AssignStmt)
	if got := vetutil.ResolveLHSVar(info, parenAssign.Lhs, 0); got != aVar {
		t.Fatalf("parenthesized LHS: got %v, want %v", got, aVar)
	}

	blankAssign := body[4].(*ast.AssignStmt)
	if got := vetutil.ResolveLHSVar(info, blankAssign.Lhs, 0); got != nil {
		t.Fatalf("blank _ LHS: got %v, want nil", got)
	}
	if cVar := vetutil.ResolveLHSVar(info, blankAssign.Lhs, 1); cVar == nil || cVar.Name() != "c" {
		t.Fatalf("second LHS after _: got %v, want var c", cVar)
	}

	fieldAssign := body[6].(*ast.AssignStmt)
	if got := vetutil.ResolveLHSVar(info, fieldAssign.Lhs, 0); got != nil {
		t.Fatalf("selector LHS: got %v, want nil", got)
	}

	derefAssign := body[8].(*ast.AssignStmt)
	if got := vetutil.ResolveLHSVar(info, derefAssign.Lhs, 0); got != nil {
		t.Fatalf("deref LHS: got %v, want nil", got)
	}

	rangeStmt := body[9].(*ast.RangeStmt)
	rangeLHS := []ast.Expr{rangeStmt.Key, rangeStmt.Value}
	if kVar := vetutil.ResolveLHSVar(info, rangeLHS, 0); kVar == nil || kVar.Name() != "k" {
		t.Fatalf("range key LHS: got %v, want var k", kVar)
	}
	if got := vetutil.ResolveLHSVar(info, rangeLHS, 1); got != nil {
		t.Fatalf("nil range value LHS: got %v, want nil", got)
	}

	namedRedecl := body[10].(*ast.AssignStmt)
	fnSig := info.Defs[fn.Name].Type().(*types.Signature)
	namedResultVar := fnSig.Results().At(0)
	if got := vetutil.ResolveLHSVar(info, namedRedecl.Lhs, 0); got != namedResultVar {
		t.Fatalf("redeclared named result var: got %v, want %v", got, namedResultVar)
	}

	// Nil and bounds guards.
	if vetutil.ResolveLHSVar(nil, aDecl.Lhs, 0) != nil {
		t.Fatal("nil info must return nil")
	}
	if vetutil.ResolveLHSVar(info, aDecl.Lhs, -1) != nil {
		t.Fatal("negative idx must return nil")
	}
	if vetutil.ResolveLHSVar(info, aDecl.Lhs, 1) != nil {
		t.Fatal("out-of-bounds idx must return nil")
	}
	if vetutil.ResolveLHSVar(info, []ast.Expr{nil}, 0) != nil {
		t.Fatal("nil lhs[idx] must return nil")
	}
	if vetutil.ResolveLHSVar(info, []ast.Expr{(*ast.Ident)(nil)}, 0) != nil {
		t.Fatal("typed nil *ast.Ident lhs[idx] must return nil")
	}
}

func TestIsDirectNilIdentAndIsNilIdent(t *testing.T) {
	src := `package exprsample
func getErr(e error) error { return e }
func normal() {
	var a error = nil
	var b error = (nil)
	var c error = ((nil))
	d := error(nil)
	e := (*int)(nil)
	f := ([]string)(nil)
	g := any(error(nil))
	h := any(((*int)(nil)))
	i := getErr(nil)
	j := new(int)
	_, _, _, _, _, _, _, _, _, _ = a, b, c, d, e, f, g, h, i, j
}
func shadowed() {
	raw := 1
	nil := &raw
	sDirect := nil
	sParen := (nil)
	sConv := (*int)(nil)
	sNested := any((*int)(nil))
	_, _, _, _ = sDirect, sParen, sConv, sNested
}
`
	_, file, info := parseAndTypeCheck(t, "nil.go", src)
	exprs := collectSingleAssignRHS(t, file)
	ast.Inspect(file, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if ok && len(vs.Names) == 1 && len(vs.Values) == 1 {
			exprs[vs.Names[0].Name] = vs.Values[0]
		}
		return true
	})

	cases := []struct {
		name       string
		wantDirect bool
		wantNil    bool
	}{
		{"a", true, true},
		{"b", true, true},
		{"c", true, true},
		{"d", false, true},
		{"e", false, true},
		{"f", false, true},
		{"g", false, true},
		{"h", false, true},
		{"i", false, false},
		{"j", false, false},
		{"sDirect", false, false},
		{"sParen", false, false},
		{"sConv", false, false},
		{"sNested", false, false},
	}
	for _, tc := range cases {
		expr := exprs[tc.name]
		if expr == nil {
			t.Fatalf("missing expr %s", tc.name)
		}
		if got := vetutil.IsDirectNilIdent(info, expr); got != tc.wantDirect {
			t.Errorf("IsDirectNilIdent(%s) = %v, want %v", tc.name, got, tc.wantDirect)
		}
		if got := vetutil.IsNilIdent(info, expr); got != tc.wantNil {
			t.Errorf("IsNilIdent(%s) = %v, want %v", tc.name, got, tc.wantNil)
		}
	}

	// Types-only info (info.Uses == nil) must still distinguish predeclared nil from shadowed nil.
	typesOnly := &types.Info{Types: info.Types}
	if !vetutil.IsDirectNilIdent(typesOnly, exprs["a"]) || !vetutil.IsDirectNilIdent(typesOnly, exprs["b"]) {
		t.Fatal("Types-only info must recognize predeclared nil via UntypedNil")
	}
	if vetutil.IsDirectNilIdent(typesOnly, exprs["sDirect"]) || vetutil.IsNilIdent(typesOnly, exprs["sConv"]) {
		t.Fatal("Types-only info must reject shadowed nil")
	}

	// info == nil fallback and nil expr guard.
	if !vetutil.IsDirectNilIdent(nil, exprs["a"]) || !vetutil.IsDirectNilIdent(nil, exprs["b"]) {
		t.Fatal("nil info fallback must accept direct nil / (nil)")
	}
	if !vetutil.IsNilIdent(nil, exprs["a"]) || !vetutil.IsNilIdent(nil, exprs["b"]) {
		t.Fatal("nil info fallback IsNilIdent must accept direct nil / (nil)")
	}
	if vetutil.IsDirectNilIdent(nil, exprs["d"]) || vetutil.IsNilIdent(nil, exprs["d"]) {
		t.Fatal("nil info cannot verify error(nil) conversion")
	}
	if vetutil.IsDirectNilIdent(nil, ast.NewIdent("other")) || vetutil.IsNilIdent(nil, ast.NewIdent("other")) {
		t.Fatal("nil info must reject non-nil ident")
	}
	if vetutil.IsDirectNilIdent(info, nil) || vetutil.IsNilIdent(info, nil) {
		t.Fatal("nil expr must return false")
	}
}

func TestUnwrapNewBuiltinArg(t *testing.T) {
	src := `package exprsample
func pair(a, b int) *int { return &a }
func variadic(xs ...int) *int { return nil }
func sample(xs []int) {
	v := 42
	nType := new(int)
	nExpr := new(true)
	nParen := (new(v))
	nLen := len(xs)
	nMulti := pair(1, 2)
	nVar := variadic(xs...)
	nNotCall := v
	_, _, _, _, _, _, _ = nType, nExpr, nParen, nLen, nMulti, nVar, nNotCall
}
func shadowedFunc() {
	new := func(x int) *int { return &x }
	sFunc := new(1)
	_ = sFunc
}
func shadowedType() {
	type new int
	sType := new(1)
	_ = sType
}
`
	_, file, info := parseAndTypeCheck(t, "new.go", src)
	exprs := collectSingleAssignRHS(t, file)

	for _, name := range []string{"nType", "nExpr", "nParen"} {
		arg, ok := vetutil.UnwrapNewBuiltinArg(info, exprs[name])
		if !ok || arg == nil {
			t.Fatalf("UnwrapNewBuiltinArg(%s) = (%v, %v), want non-nil arg, true", name, arg, ok)
		}
	}
	if arg, _ := vetutil.UnwrapNewBuiltinArg(info, exprs["nType"]); !vetutil.IsTypeExpr(info, arg) {
		t.Fatal("new(int) argument must be recognized as a type expr")
	}
	if arg, _ := vetutil.UnwrapNewBuiltinArg(info, exprs["nExpr"]); !vetutil.IsBoolConstExpr(info, arg, true) {
		t.Fatal("new(true) argument must be recognized as bool const true")
	}

	for _, name := range []string{"nLen", "nMulti", "nVar", "nNotCall", "sFunc", "sType"} {
		if arg, ok := vetutil.UnwrapNewBuiltinArg(info, exprs[name]); ok || arg != nil {
			t.Errorf("UnwrapNewBuiltinArg(%s) = (%v, %v), want (nil, false)", name, arg, ok)
		}
	}
	if arg, ok := vetutil.UnwrapNewBuiltinArg(nil, exprs["nType"]); ok || arg != nil {
		t.Fatal("nil info must return (nil, false)")
	}
	if arg, ok := vetutil.UnwrapNewBuiltinArg(info, nil); ok || arg != nil {
		t.Fatal("nil expr must return (nil, false)")
	}
	if arg, ok := vetutil.UnwrapNewBuiltinArg(info, &ast.CallExpr{Fun: ast.NewIdent("new"), Args: []ast.Expr{nil}}); ok || arg != nil {
		t.Fatal("nil arg slot must return (nil, false)")
	}
}

func TestUnwrapSingleTypeConversionAndIsTypeExpr(t *testing.T) {
	src := `package exprsample
type Box[T any] struct{ V T }
func fn(x error) error { return x }
func vfn(xs ...int) int { return len(xs) }
func sample(xs []int) {
	cErr := error(nil)
	cParenErr := (error)(nil)
	cPtr := (*int)(nil)
	cSlice := (([]string))(nil)
	cGeneric := Box[int](Box[int]{V: 1})
	cFn := fn(nil)
	cVar := vfn(xs...)
	cNew := new(int)
	_, _, _, _, _, _, _, _ = cErr, cParenErr, cPtr, cSlice, cGeneric, cFn, cVar, cNew
}
`
	_, file, info := parseAndTypeCheck(t, "conv.go", src)
	exprs := collectSingleAssignRHS(t, file)

	for _, name := range []string{"cErr", "cParenErr", "cPtr", "cSlice", "cGeneric"} {
		call := exprs[name].(*ast.CallExpr)
		if !vetutil.IsTypeExpr(info, call.Fun) {
			t.Errorf("IsTypeExpr(%s.Fun) = false, want true", name)
		}
		arg, ok := vetutil.UnwrapSingleTypeConversion(info, exprs[name])
		if !ok || arg != call.Args[0] {
			t.Errorf("UnwrapSingleTypeConversion(%s) = (%v, %v), want (%v, true)", name, arg, ok, call.Args[0])
		}
	}

	// Partial Types map containing only the unparenthesized inner type expression.
	parenCall := exprs["cParenErr"].(*ast.CallExpr)
	innerType := ast.Unparen(parenCall.Fun)
	partialInfo := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{innerType: info.Types[innerType]},
	}
	if !vetutil.IsTypeExpr(partialInfo, parenCall.Fun) {
		t.Fatal("IsTypeExpr must check info.Types[ast.Unparen(expr)] when outer ParenExpr is absent")
	}

	for _, name := range []string{"cFn", "cVar", "cNew"} {
		call := exprs[name].(*ast.CallExpr)
		if vetutil.IsTypeExpr(info, call.Fun) {
			t.Errorf("IsTypeExpr(%s.Fun) = true, want false", name)
		}
		if arg, ok := vetutil.UnwrapSingleTypeConversion(info, exprs[name]); ok || arg != nil {
			t.Errorf("UnwrapSingleTypeConversion(%s) = (%v, %v), want (nil, false)", name, arg, ok)
		}
	}

	if vetutil.IsTypeExpr(nil, parenCall.Fun) || vetutil.IsTypeExpr(info, nil) {
		t.Fatal("IsTypeExpr must guard nil info and nil expr")
	}
	if arg, ok := vetutil.UnwrapSingleTypeConversion(nil, exprs["cErr"]); ok || arg != nil {
		t.Fatal("nil info must return (nil, false)")
	}
	if arg, ok := vetutil.UnwrapSingleTypeConversion(info, nil); ok || arg != nil {
		t.Fatal("nil expr must return (nil, false)")
	}
}

func TestIsBoolConstExpr(t *testing.T) {
	src := `package exprsample
type MyBool bool
const (
	typedTrue  MyBool = true
	typedFalse MyBool = false
)
func sample(b bool) {
	bTrue := true
	bFalse := false
	bNotFalse := !false
	bCmp := 1 == 1
	bAnd := true && false
	bParen := (true)
	bDeepParen := ((!false))
	bTypedTrue := typedTrue
	bTypedFalse := typedFalse
	bTypedConv := MyBool(true)
	bVar := b
	bAny := any(true)
	_, _, _, _, _, _, _, _, _, _, _, _ = bTrue, bFalse, bNotFalse, bCmp, bAnd, bParen, bDeepParen, bTypedTrue, bTypedFalse, bTypedConv, bVar, bAny
}
func shadowedVar() {
	true := false
	sVarTrue := true
	_ = sVarTrue
}
func shadowedBoolConst() {
	const true = false
	sConstFalse := true
	_ = sConstFalse
}
func shadowedIntConst() {
	const true = 1
	sIntConst := true
	_ = sIntConst
}
`
	_, file, info := parseAndTypeCheck(t, "bool.go", src)
	exprs := collectSingleAssignRHS(t, file)

	cases := []struct {
		name      string
		wantTrue  bool
		wantFalse bool
	}{
		{"bTrue", true, false},
		{"bFalse", false, true},
		{"bNotFalse", true, false},
		{"bCmp", true, false},
		{"bAnd", false, true},
		{"bParen", true, false},
		{"bDeepParen", true, false},
		{"bTypedTrue", true, false},
		{"bTypedFalse", false, true},
		{"bTypedConv", true, false},
		{"bVar", false, false},
		{"bAny", false, false},
		{"sVarTrue", false, false},
		{"sConstFalse", false, true},
		{"sIntConst", false, false},
	}
	for _, tc := range cases {
		expr := exprs[tc.name]
		if expr == nil {
			t.Fatalf("missing expr %s", tc.name)
		}
		if got := vetutil.IsBoolConstExpr(info, expr, true); got != tc.wantTrue {
			t.Errorf("IsBoolConstExpr(%s, true) = %v, want %v", tc.name, got, tc.wantTrue)
		}
		if got := vetutil.IsBoolConstExpr(info, expr, false); got != tc.wantFalse {
			t.Errorf("IsBoolConstExpr(%s, false) = %v, want %v", tc.name, got, tc.wantFalse)
		}
	}

	// Partial info with only info.Types[ast.Unparen(expr)] populated.
	deepParen := exprs["bDeepParen"]
	innerExpr := ast.Unparen(deepParen)
	unparenOnlyInfo := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{innerExpr: info.Types[innerExpr]},
	}
	if !vetutil.IsBoolConstExpr(unparenOnlyInfo, deepParen, true) || vetutil.IsBoolConstExpr(unparenOnlyInfo, deepParen, false) {
		t.Fatal("IsBoolConstExpr must check info.Types[ast.Unparen(expr)]")
	}

	// Fallback to info.Uses[id].(*types.Const) when info.Types is empty.
	usesOnlyInfo := &types.Info{Uses: info.Uses}
	if !vetutil.IsBoolConstExpr(usesOnlyInfo, exprs["bTypedTrue"], true) || vetutil.IsBoolConstExpr(usesOnlyInfo, exprs["bTypedTrue"], false) {
		t.Fatal("IsBoolConstExpr must fall back to info.Uses[id].(*types.Const)")
	}
	if vetutil.IsBoolConstExpr(usesOnlyInfo, exprs["sVarTrue"], true) || vetutil.IsBoolConstExpr(usesOnlyInfo, exprs["sVarTrue"], false) {
		t.Fatal("Uses-only fallback must reject shadowed var true")
	}

	if vetutil.IsBoolConstExpr(nil, exprs["bTrue"], true) || vetutil.IsBoolConstExpr(info, nil, true) {
		t.Fatal("IsBoolConstExpr must guard nil info and nil expr")
	}
}

func TestUnwrapCompositeLit(t *testing.T) {
	src := `package exprsample
type T struct{ A int }
func mk() T { return T{} }
func sample() {
	x := T{}
	cDirect := T{A: 1}
	cParen := (T{A: 2})
	cAddr := &T{A: 3}
	cParenAddr := (&T{A: 4})
	cAddrParen := &(T{A: 5})
	cDeep := ((&(T{A: 6})))
	cVar := x
	cAddrVar := &x
	cCall := mk()
	_, _, _, _, _, _, _, _, _ = cDirect, cParen, cAddr, cParenAddr, cAddrParen, cDeep, cVar, cAddrVar, cCall
}
`
	_, file, _ := parseAndTypeCheck(t, "lit.go", src)
	exprs := collectSingleAssignRHS(t, file)

	for _, name := range []string{"cDirect", "cParen", "cAddr", "cParenAddr", "cAddrParen", "cDeep"} {
		if lit := vetutil.UnwrapCompositeLit(exprs[name]); lit == nil {
			t.Errorf("UnwrapCompositeLit(%s) = nil, want *ast.CompositeLit", name)
		}
	}
	for _, name := range []string{"cVar", "cAddrVar", "cCall"} {
		if lit := vetutil.UnwrapCompositeLit(exprs[name]); lit != nil {
			t.Errorf("UnwrapCompositeLit(%s) = %v, want nil", name, lit)
		}
	}
	if vetutil.UnwrapCompositeLit(nil) != nil {
		t.Fatal("UnwrapCompositeLit(nil) must return nil")
	}
}

func TestEnclosingFunc(t *testing.T) {
	src := `package exprsample
var topVar = 1
type S struct{}
func Top(a int) bool {
	topStmt := a > 0
	outerLit := func(b string) int {
		outerLitStmt := len(b)
		innerLit := func() {
			innerLitStmt := outerLitStmt + 1
			_ = innerLitStmt
		}
		innerLit()
		return outerLitStmt
	}
	_ = outerLit("x")
	return topStmt
}
func (S) Method() error {
	return nil
}
func adjA(){};func adjB(){}
`
	fset, file, info := parseAndTypeCheck(t, "enclosing.go", src)
	pass := &analysis.Pass{
		Fset:      fset,
		Files:     []*ast.File{file},
		TypesInfo: info,
	}

	topVarDecl := file.Decls[0]
	topDecl := file.Decls[2].(*ast.FuncDecl)
	topStmt := topDecl.Body.List[0]
	outerLit := topDecl.Body.List[1].(*ast.AssignStmt).Rhs[0].(*ast.FuncLit)
	outerLitStmt := outerLit.Body.List[0]
	innerLit := outerLit.Body.List[1].(*ast.AssignStmt).Rhs[0].(*ast.FuncLit)
	innerLitStmt := innerLit.Body.List[0]
	methodDecl := file.Decls[3].(*ast.FuncDecl)
	methodRet := methodDecl.Body.List[0]
	adjBDecl := file.Decls[5].(*ast.FuncDecl)

	assertEnclosingFunc(t, pass, topStmt, topDecl, "Top", 1, 1)
	assertEnclosingFunc(t, pass, methodRet, methodDecl, "Method", 0, 1)
	assertEnclosingFunc(t, pass, outerLitStmt, outerLit, "", 1, 1)
	assertEnclosingFunc(t, pass, innerLitStmt, innerLit, "", 0, 0)

	// Self-match prevention: passing a FuncLit/FuncDecl returns its outer enclosing func, never itself.
	assertEnclosingFunc(t, pass, outerLit, topDecl, "Top", 1, 1)
	assertEnclosingFunc(t, pass, innerLit, outerLit, "", 1, 1)
	assertNoEnclosingFunc(t, pass, topDecl, "topDecl target must not self-match")
	assertNoEnclosingFunc(t, pass, adjBDecl, "adjacent func adjB must not be enclosed by adjA")
	assertNoEnclosingFunc(t, pass, topVarDecl, "top-level var decl must have no enclosing func")
}

func TestEnclosingFuncGuards(t *testing.T) {
	src := `package exprsample
func Top(a int) bool {
	return a > 0
}
`
	fset, file, info := parseAndTypeCheck(t, "enclosing_guards.go", src)
	pass := &analysis.Pass{
		Fset:      fset,
		Files:     []*ast.File{file},
		TypesInfo: info,
	}
	topDecl := file.Decls[0].(*ast.FuncDecl)
	topStmt := topDecl.Body.List[0]

	// Malformed FuncDecl with Name == nil must not panic.
	malformedDecl := &ast.FuncDecl{
		Type: topDecl.Type,
		Body: topDecl.Body,
	}
	malformedFile := &ast.File{
		Package: file.Package,
		Name:    file.Name,
		Decls:   []ast.Decl{malformedDecl},
	}
	malformedPass := &analysis.Pass{
		Fset:      fset,
		Files:     []*ast.File{malformedFile},
		TypesInfo: info,
	}
	if fn, name, sig := vetutil.EnclosingFunc(malformedPass, topStmt); fn != malformedDecl || name != "" || sig != nil {
		t.Fatalf("malformed FuncDecl with nil Name: got (%v, %q, %v)", fn, name, sig)
	}

	assertNoEnclosingFunc(t, nil, topStmt, "nil pass")
	assertNoEnclosingFunc(t, pass, nil, "nil target")
	assertNoEnclosingFunc(t, pass, (*ast.Ident)(nil), "typed nil target")
	assertNoEnclosingFunc(t, pass, ast.NewIdent("noPos"), "invalid target Pos")
	assertNoEnclosingFunc(t, &analysis.Pass{Files: pass.Files}, topStmt, "nil TypesInfo")
}

func assertEnclosingFunc(t *testing.T, pass *analysis.Pass, target, wantFn ast.Node, wantName string, wantParams, wantResults int) {
	t.Helper()
	fn, name, sig := vetutil.EnclosingFunc(pass, target)
	if fn != wantFn || name != wantName || sig == nil {
		t.Fatalf("EnclosingFunc = (%v, %q, %v), want (%v, %q, non-nil sig)", fn, name, sig, wantFn, wantName)
	}
	if sig.Params().Len() != wantParams || sig.Results().Len() != wantResults {
		t.Fatalf("EnclosingFunc sig params/results = (%d, %d), want (%d, %d)", sig.Params().Len(), sig.Results().Len(), wantParams, wantResults)
	}
}

func assertNoEnclosingFunc(t *testing.T, pass *analysis.Pass, target ast.Node, label string) {
	t.Helper()
	if fn, name, sig := vetutil.EnclosingFunc(pass, target); fn != nil || name != "" || sig != nil {
		t.Fatalf("%s: got (%v, %q, %v), want zero values", label, fn, name, sig)
	}
}

func TestIsCompileTimePureExprConvAndNew(t *testing.T) {
	src := `package exprsample
func sample(x int) {
	pNewType := new(int)
	pNewConst := new(true)
	pNewVar := new(x)
	pConvNil := (*int)(nil)
	pParenConv := (error)(nil)
	pIntConv := ((int))(1)
	pVarConv := int(x)
	_, _, _, _, _, _, _ = pNewType, pNewConst, pNewVar, pConvNil, pParenConv, pIntConv, pVarConv
}
func shadowedNew() {
	new := func(v int) *int { return &v }
	pShadowNew := new(1)
	_ = pShadowNew
}
`
	_, file, info := parseAndTypeCheck(t, "pure.go", src)
	exprs := collectSingleAssignRHS(t, file)

	cases := []struct {
		name string
		want bool
	}{
		{"pNewType", true},
		{"pNewConst", true},
		{"pNewVar", false},
		{"pConvNil", true},
		{"pParenConv", true},
		{"pIntConv", true},
		{"pVarConv", false},
		{"pShadowNew", false},
	}
	for _, tc := range cases {
		if got := vetutil.IsCompileTimePureExpr(info, exprs[tc.name]); got != tc.want {
			t.Errorf("IsCompileTimePureExpr(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
