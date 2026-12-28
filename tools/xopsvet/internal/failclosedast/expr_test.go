package failclosedast_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"github.com/wentf9/xops-cli/tools/xopsvet/internal/failclosedast"
)

func parseAndTypeCheck(t *testing.T, filename, src string) (*ast.File, *types.Info) {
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
	if _, err := conf.Check("example.com/fcsample", fset, []*ast.File{file}, info); err != nil {
		t.Fatalf("type-check %s: %v", filename, err)
	}
	return file, info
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

func TestIsUnwrappedBoolConst(t *testing.T) {
	src := `package fcsample
type MyBool bool
func sample(b bool) {
	cTrue := true
	cFalse := false
	cParen := (true)
	cNotFalse := !false
	cNewTrue := new(true)
	cNewFalse := new(false)
	cAnyTrue := any(true)
	cAnyFalse := any(false)
	cMyTrue := MyBool(true)
	cAnyNewTrue := any(new(true))
	cAnyNewFalse := any(new(false))
	cNewMyTrue := new(MyBool(true))
	cNewMyFalse := new(MyBool(false))
	cDeepTrue := any(new(MyBool(true)))
	cDeepFalse := new(any(MyBool(false)))
	cNewType := new(bool)
	cNilPtr := (*bool)(nil)
	cVar := b
	_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ =
		cTrue, cFalse, cParen, cNotFalse, cNewTrue, cNewFalse, cAnyTrue, cAnyFalse,
		cMyTrue, cAnyNewTrue, cAnyNewFalse, cNewMyTrue, cNewMyFalse, cDeepTrue,
		cDeepFalse, cNewType, cNilPtr, cVar
}
func shadowed() {
	new := func(v bool) *bool { return &v }
	sShadowNew := new(true)
	true := false
	sShadowTrue := true
	_, _ = sShadowNew, sShadowTrue
}
`
	file, info := parseAndTypeCheck(t, "unwrapped_bool.go", src)
	exprs := collectSingleAssignRHS(t, file)

	cases := []struct {
		name      string
		wantTrue  bool
		wantFalse bool
	}{
		{"cTrue", true, false},
		{"cFalse", false, true},
		{"cParen", true, false},
		{"cNotFalse", true, false},
		{"cNewTrue", true, false},
		{"cNewFalse", false, true},
		{"cAnyTrue", true, false},
		{"cAnyFalse", false, true},
		{"cMyTrue", true, false},
		{"cAnyNewTrue", true, false},
		{"cAnyNewFalse", false, true},
		{"cNewMyTrue", true, false},
		{"cNewMyFalse", false, true},
		{"cDeepTrue", true, false},
		{"cDeepFalse", false, true},
		{"cNewType", false, false},
		{"cNilPtr", false, false},
		{"cVar", false, false},
		{"sShadowNew", false, false},
		{"sShadowTrue", false, false},
	}
	for _, tc := range cases {
		expr := exprs[tc.name]
		if got := failclosedast.IsUnwrappedBoolConst(info, expr, true); got != tc.wantTrue {
			t.Errorf("IsUnwrappedBoolConst(%s, true) = %v, want %v", tc.name, got, tc.wantTrue)
		}
		if got := failclosedast.IsUnwrappedBoolConst(info, expr, false); got != tc.wantFalse {
			t.Errorf("IsUnwrappedBoolConst(%s, false) = %v, want %v", tc.name, got, tc.wantFalse)
		}
	}
	if failclosedast.IsUnwrappedBoolConst(nil, exprs["cTrue"], true) || failclosedast.IsUnwrappedBoolConst(info, nil, true) {
		t.Fatal("nil info or nil expr must return false")
	}
}

func TestIsPermissiveExpr(t *testing.T) {
	src := `package fcsample
import (
	"errors"
	"fmt"
)
type Verdict int
const (
	VerdictDeny Verdict = iota + 1
	VerdictAllow
	RetryStatus
	SupportedDialect
)
type AllowPtr *int
type AllowType int
type DenyType int
type DecisionAllow struct{}
type Decision struct {
	Allowed any
	Denied  any
	Flag    any
}
type AllowResult struct {
	Denied bool
}
const allowFalse = false
func allowAction() int { return 1 }
func denyAction() int { return 0 }
func sample(errAllow error, permVar int, otherVar int) {
	pNil := error(nil)
	pAllowPtrNil := AllowPtr(nil)
	pFalse := false
	pAllowFalse := allowFalse
	pNewFalse := new(false)
	pAnyFalse := any(false)
	pTrue := true
	pNewTrue := new(true)
	pAnyTrue := any(true)
	pPermVar := permVar
	pOtherVar := otherVar
	pDecAllow := Decision{Allowed: true}
	pDecAllowNew := Decision{Allowed: new(true)}
	pDecDeniedTrue := Decision{Denied: true}
	pDecDeniedNewTrue := Decision{Denied: new(true)}
	pDecDeniedAnyNewTrue := Decision{Denied: any(new(true))}
	pDecDeniedFalse := Decision{Denied: false}
	pDecDeniedNewFalse := Decision{Denied: new(false)}
	pDecDeniedAnyNewFalse := Decision{Denied: any(new(false))}
	pDecAllowedFalse := &Decision{Allowed: false}
	pAllowResultDenied := AllowResult{Denied: true}
	pNewVerdictAllow := new(VerdictAllow)
	pNewVerdictDeny := new(VerdictDeny)
	pNewDecAllow := new(Decision{Allowed: true})
	pNewPtrAllow := new(*DecisionAllow)
	pAnyVerdictAllow := any(VerdictAllow)
	pAllowTypeZero := AllowType(0)
	pDenyTypeAllow := DenyType(VerdictAllow)
	pErrAllowVal := errAllow
	pErrorsNew := errors.New("allow")
	pFmtErrorf := fmt.Errorf("allow: %w", errAllow)
	pErrorsJoin := errors.Join(errAllow)
	pAllowCall := allowAction()
	pDenyCall := denyAction()
	pRetry := RetryStatus
	pSupported := SupportedDialect
	_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ =
		pNil, pAllowPtrNil, pFalse, pAllowFalse, pNewFalse, pAnyFalse, pTrue, pNewTrue,
		pAnyTrue, pPermVar, pOtherVar, pDecAllow, pDecAllowNew, pDecDeniedTrue, pDecDeniedNewTrue,
		pDecDeniedAnyNewTrue, pDecDeniedFalse, pDecDeniedNewFalse, pDecDeniedAnyNewFalse,
		pDecAllowedFalse, pAllowResultDenied, pNewVerdictAllow, pNewVerdictDeny, pNewDecAllow,
		pNewPtrAllow, pAnyVerdictAllow, pAllowTypeZero, pDenyTypeAllow, pErrAllowVal, pErrorsNew,
		pFmtErrorf, pErrorsJoin, pAllowCall, pDenyCall
	_, _ = pRetry, pSupported
}
`
	file, info := parseAndTypeCheck(t, "permissive.go", src)
	exprs := collectSingleAssignRHS(t, file)

	var permVarObj *types.Var
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "permVar" {
			if v, ok := info.Defs[id].(*types.Var); ok {
				permVarObj = v
			}
		}
		return true
	})
	if permVarObj == nil {
		t.Fatal("failed to locate permVar *types.Var")
	}

	secCtx := failclosedast.EvalContext{
		Info:           info,
		Policy:         failclosedast.SecurityPolarityPolicy(),
		PermissiveVars: map[*types.Var]bool{permVarObj: true},
	}
	enumCtx := failclosedast.EvalContext{
		Info:           info,
		Policy:         failclosedast.EnumPolarityPolicy(),
		PermissiveVars: map[*types.Var]bool{permVarObj: true},
	}

	cases := []struct {
		name     string
		wantSec  bool
		wantEnum bool
	}{
		{"pNil", false, false},
		{"pAllowPtrNil", false, false},
		{"pFalse", false, false},
		{"pAllowFalse", false, false},
		{"pNewFalse", false, false},
		{"pAnyFalse", false, false},
		{"pTrue", true, true},
		{"pNewTrue", true, true},
		{"pAnyTrue", true, true},
		{"pPermVar", true, true},
		{"pOtherVar", false, false},
		{"pDecAllow", true, true},
		{"pDecAllowNew", true, true},
		{"pDecDeniedTrue", false, false},
		{"pDecDeniedNewTrue", false, false},
		{"pDecDeniedAnyNewTrue", false, false},
		{"pDecDeniedFalse", true, true},
		{"pDecDeniedNewFalse", true, true},
		{"pDecDeniedAnyNewFalse", true, true},
		{"pDecAllowedFalse", false, false},
		{"pAllowResultDenied", true, true},
		{"pNewVerdictAllow", true, true},
		{"pNewVerdictDeny", false, false},
		{"pNewDecAllow", true, true},
		{"pNewPtrAllow", false, false},
		{"pAnyVerdictAllow", true, true},
		{"pAllowTypeZero", true, true},
		{"pDenyTypeAllow", true, true},
		{"pErrAllowVal", false, false},
		{"pErrorsNew", false, false},
		{"pFmtErrorf", false, false},
		{"pErrorsJoin", false, false},
		{"pAllowCall", true, true},
		{"pDenyCall", false, false},
		{"pRetry", false, true},
		{"pSupported", false, true},
	}
	for _, tc := range cases {
		expr := exprs[tc.name]
		if got := failclosedast.IsPermissiveExpr(secCtx, expr); got != tc.wantSec {
			t.Errorf("security IsPermissiveExpr(%s) = %v, want %v", tc.name, got, tc.wantSec)
		}
		if got := failclosedast.IsPermissiveExpr(enumCtx, expr); got != tc.wantEnum {
			t.Errorf("enum IsPermissiveExpr(%s) = %v, want %v", tc.name, got, tc.wantEnum)
		}
	}
	if failclosedast.IsPermissiveExpr(secCtx, nil) {
		t.Fatal("nil expr must not be permissive")
	}
}

func TestIsPermissiveExprHookPropagation(t *testing.T) {
	src := `package fcsample
type Decision struct {
	Allowed any
	Flag    any
}
func sample() {
	allowFn := func() bool { return false }
	neutralFn := func() bool { return true }
	hSafeAllowCall := allowFn()
	hPermNeutralCall := neutralFn()
	hCompNeutral := Decision{Allowed: neutralFn()}
	hCompSafeAllow := Decision{Flag: allowFn()}
	hNewNeutral := new(neutralFn())
	hConvNeutral := any(neutralFn())
	hNested := new(Decision{Flag: any(neutralFn())})
	_, _, _, _, _, _, _ = hSafeAllowCall, hPermNeutralCall, hCompNeutral, hCompSafeAllow, hNewNeutral, hConvNeutral, hNested
}
`
	file, info := parseAndTypeCheck(t, "hook.go", src)
	exprs := collectSingleAssignRHS(t, file)

	hook := func(expr ast.Expr) (bool, bool) {
		call, ok := ast.Unparen(expr).(*ast.CallExpr)
		if !ok {
			return false, false
		}
		id, ok := ast.Unparen(call.Fun).(*ast.Ident)
		if !ok {
			return false, false
		}
		switch id.Name {
		case "allowFn":
			return false, true
		case "neutralFn":
			return true, true
		default:
			return false, false
		}
	}

	ctx := failclosedast.EvalContext{
		Info:               info,
		Policy:             failclosedast.SecurityPolarityPolicy(),
		EvalPermissiveCall: hook,
	}

	cases := []struct {
		name string
		want bool
	}{
		// Three-state (false, true) short-circuits before RightmostIdent("allowFn").
		{"hSafeAllowCall", false},
		// Three-state (true, true) marks neutral-named permissive closure as permissive.
		{"hPermNeutralCall", true},
		// Hook propagates through CompositeLit, new(...), single type conversion, and combinations.
		{"hCompNeutral", true},
		{"hCompSafeAllow", false},
		{"hNewNeutral", true},
		{"hConvNeutral", true},
		{"hNested", true},
	}
	for _, tc := range cases {
		if got := failclosedast.IsPermissiveExpr(ctx, exprs[tc.name]); got != tc.want {
			t.Errorf("IsPermissiveExpr(%s) with hook = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Unhandled hook (false, false) must fall through to RightmostIdent("allowFn") == true.
	unhandledCtx := failclosedast.EvalContext{
		Info:               info,
		Policy:             failclosedast.SecurityPolarityPolicy(),
		EvalPermissiveCall: func(ast.Expr) (bool, bool) { return false, false },
	}
	if !failclosedast.IsPermissiveExpr(unhandledCtx, exprs["hSafeAllowCall"]) {
		t.Fatal("unhandled hook must fall through to permissive RightmostIdent")
	}
}

func TestIsFailClosedValueExprAndErrorCall(t *testing.T) {
	src := `package fcsample
import (
	"errors"
	"fmt"
)
type MyBool bool
type Verdict int
const (
	VerdictDeny Verdict = iota + 1
	VerdictAllow
	StopAction
	UnsupportedDialect
)
type DenyErr *int
type DecisionDeny struct{}
type Decision struct {
	Allowed any
	Denied  any
	Err     error
	Verdict Verdict
}
type DenyResult struct{}
type AllowResult struct {
	Denied bool
}
type AllowWrap Verdict
type DenyWrap int
func newDenyErr() error { return errors.New("denied") }
func allowErr() error { return nil }
func buildErr() error { return errors.New("build") }
func sample() {
	fNil := error(nil)
	fDenyErrNil := DenyErr(nil)
	fPtrDenyNil := (*DecisionDeny)(nil)
	fFalse := false
	fTrue := true
	fNewFalse := new(false)
	fNewTrue := new(true)
	fAnyFalse := any(false)
	fErrorsNew := errors.New("denied")
	fFmtErrorf := fmt.Errorf("bad")
	fNewDenyErr := newDenyErr()
	fBuildErr := buildErr()
	fAllowErr := allowErr()
	fFuncLitIIFE := func() error { return nil }()
	fParenFuncLitIIFE := (func() error { return errors.New("x") })()
	fNewVerdictDeny := new(VerdictDeny)
	fNewVerdictAllow := new(VerdictAllow)
	fNewPtrDeny := new(*DecisionDeny)
	fDenyResult := DenyResult{}
	fAllowResultDenied := AllowResult{Denied: true}
	fDecDeniedTrue := Decision{Denied: true}
	fDecDeniedNewTrue := Decision{Denied: new(true)}
	fDecDeniedAnyNewTrue := Decision{Denied: any(new(true))}
	fDecAllowedFalse := Decision{Allowed: false}
	fDecAllowedNewFalse := Decision{Allowed: new(false)}
	fDecAllowedNewMyFalse := Decision{Allowed: new(MyBool(false))}
	fDecDeniedFalse := Decision{Denied: false}
	fDecDeniedNewFalse := Decision{Denied: new(false)}
	fDecErr := Decision{Err: errors.New("denied")}
	fDecFuncLitErr := Decision{Err: func() error { return nil }()}
	fDecVerdictDeny := Decision{Verdict: VerdictDeny}
	fPositionalDeny := []Verdict{VerdictDeny}
	fPositionalAllow := []Verdict{VerdictAllow}
	fAllowWrapDeny := AllowWrap(VerdictDeny)
	fAnyVerdictDeny := any(VerdictDeny)
	fDenyWrapZero := DenyWrap(0)
	fStopAction := StopAction
	fUnsupported := UnsupportedDialect
	_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ =
		fNil, fDenyErrNil, fPtrDenyNil, fFalse, fTrue, fNewFalse, fNewTrue, fAnyFalse,
		fErrorsNew, fFmtErrorf, fNewDenyErr, fBuildErr, fAllowErr, fFuncLitIIFE,
		fParenFuncLitIIFE, fNewVerdictDeny, fNewVerdictAllow, fNewPtrDeny, fDenyResult,
		fAllowResultDenied, fDecDeniedTrue, fDecDeniedNewTrue, fDecDeniedAnyNewTrue,
		fDecAllowedFalse, fDecAllowedNewFalse, fDecAllowedNewMyFalse, fDecDeniedFalse,
		fDecDeniedNewFalse, fDecErr, fDecFuncLitErr, fDecVerdictDeny, fPositionalDeny,
		fPositionalAllow, fAllowWrapDeny, fAnyVerdictDeny, fDenyWrapZero, fStopAction, fUnsupported
}
`
	file, info := parseAndTypeCheck(t, "failclosed_val.go", src)
	exprs := collectSingleAssignRHS(t, file)

	sec := failclosedast.SecurityPolarityPolicy()
	enum := failclosedast.EnumPolarityPolicy()

	errCallCases := []struct {
		name string
		want bool
	}{
		{"fErrorsNew", true},
		{"fFmtErrorf", true},
		{"fNewDenyErr", true},
		{"fBuildErr", true},
		{"fAllowErr", false},
		{"fNil", false},
		{"fFuncLitIIFE", false},
		{"fParenFuncLitIIFE", false},
	}
	for _, tc := range errCallCases {
		if got := failclosedast.IsFailClosedErrorCall(info, sec, exprs[tc.name]); got != tc.want {
			t.Errorf("IsFailClosedErrorCall(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	if failclosedast.IsFailClosedErrorCall(nil, sec, exprs["fErrorsNew"]) || failclosedast.IsFailClosedErrorCall(info, sec, nil) {
		t.Fatal("IsFailClosedErrorCall must guard nil info/expr")
	}

	valCases := []struct {
		name     string
		wantSec  bool
		wantEnum bool
	}{
		{"fNil", false, false},
		{"fDenyErrNil", false, false},
		{"fPtrDenyNil", false, false},
		{"fFalse", true, true},
		{"fTrue", false, false},
		{"fNewFalse", true, true},
		{"fNewTrue", false, false},
		{"fAnyFalse", true, true},
		{"fErrorsNew", true, true},
		{"fFmtErrorf", true, true},
		{"fNewDenyErr", true, true},
		{"fBuildErr", true, true},
		{"fAllowErr", false, false},
		{"fFuncLitIIFE", false, false},
		{"fParenFuncLitIIFE", false, false},
		{"fNewVerdictDeny", true, true},
		{"fNewVerdictAllow", false, false},
		{"fNewPtrDeny", false, false},
		{"fDenyResult", true, true},
		{"fAllowResultDenied", false, false},
		{"fDecDeniedTrue", true, true},
		{"fDecDeniedNewTrue", true, true},
		{"fDecDeniedAnyNewTrue", true, true},
		{"fDecAllowedFalse", true, true},
		{"fDecAllowedNewFalse", true, true},
		{"fDecAllowedNewMyFalse", true, true},
		{"fDecDeniedFalse", false, false},
		{"fDecDeniedNewFalse", false, false},
		{"fDecErr", true, true},
		{"fDecFuncLitErr", false, false},
		{"fDecVerdictDeny", true, true},
		{"fPositionalDeny", true, true},
		{"fPositionalAllow", false, false},
		{"fAllowWrapDeny", false, false},
		{"fAnyVerdictDeny", true, true},
		{"fDenyWrapZero", true, true},
		{"fStopAction", false, true},
		{"fUnsupported", false, true},
	}
	for _, tc := range valCases {
		expr := exprs[tc.name]
		if got := failclosedast.IsFailClosedValueExpr(info, sec, expr); got != tc.wantSec {
			t.Errorf("security IsFailClosedValueExpr(%s) = %v, want %v", tc.name, got, tc.wantSec)
		}
		if got := failclosedast.IsFailClosedValueExpr(info, enum, expr); got != tc.wantEnum {
			t.Errorf("enum IsFailClosedValueExpr(%s) = %v, want %v", tc.name, got, tc.wantEnum)
		}
	}
	if failclosedast.IsFailClosedValueExpr(info, sec, nil) {
		t.Fatal("nil expr must not be fail-closed")
	}
}

func TestReturnsBareNilError(t *testing.T) {
	src := `package fcsample
import "errors"
type Verdict int
const VerdictDeny Verdict = 1
type DenyErr *int
type Decision struct {
	Allowed any
	Denied  any
	Err     error
}
type AllowResult struct{ Denied bool }
type AllowWrap Verdict
func helper() (Decision, error) { return Decision{}, errors.New("denied") }
func retBareNil() error { return nil }
func retTypedNil() error { return error(nil) }
func retErr() error { return errors.New("denied") }
func retEmptyStructNil() (Decision, error) { return Decision{}, nil }
func retAllowedFalseNil() (Decision, error) { return Decision{Allowed: false}, nil }
func retDeniedNewTrueNil() (Decision, error) { return Decision{Denied: new(true)}, nil }
func retDeniedNewFalseNil() (Decision, error) { return Decision{Denied: new(false)}, nil }
func retErrFieldNil() (Decision, error) { return Decision{Err: errors.New("denied")}, nil }
func retAllowResultNil() (any, error) { return AllowResult{Denied: true}, nil }
func retAllowWrapNil() (any, error) { return AllowWrap(VerdictDeny), nil }
func retFuncLitIIFENil() (any, error) { return func() error { return nil }(), nil }
func retDenyErrNil() (any, error) { return DenyErr(nil), nil }
func retVerdictDenyNil() (any, error) { return VerdictDeny, nil }
func retMultiValHelper() (Decision, error) { return helper() }
`
	file, info := parseAndTypeCheck(t, "bare_nil.go", src)
	sec := failclosedast.SecurityPolarityPolicy()

	want := map[string]bool{
		"retBareNil":           true,
		"retTypedNil":          true,
		"retErr":               false,
		"retEmptyStructNil":    true,
		"retAllowedFalseNil":   false,
		"retDeniedNewTrueNil":  false,
		"retDeniedNewFalseNil": true,
		"retErrFieldNil":       false,
		"retAllowResultNil":    true,
		"retAllowWrapNil":      true,
		"retFuncLitIIFENil":    true,
		"retDenyErrNil":        true,
		"retVerdictDenyNil":    false,
		"retMultiValHelper":    false,
	}

	checked := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		expected, tracked := want[fn.Name.Name]
		if !tracked {
			continue
		}
		checked++
		sig := info.Defs[fn.Name].Type().(*types.Signature)
		ret := fn.Body.List[0].(*ast.ReturnStmt)
		if got := failclosedast.ReturnsBareNilError(info, sec, sig, ret.Results); got != expected {
			t.Errorf("ReturnsBareNilError(%s) = %v, want %v", fn.Name.Name, got, expected)
		}
	}
	if checked != len(want) {
		t.Fatalf("checked %d functions, want %d", checked, len(want))
	}
	if failclosedast.ReturnsBareNilError(info, sec, nil, nil) {
		t.Fatal("nil sig must return false")
	}
}

func TestHasPermissiveNamedResult(t *testing.T) {
	src := `package fcsample
func namedRes() (ok bool, err error) { return }
func unnamedRes() (bool, error) { return false, nil }
func blankRes() (_ bool, err error) { return false, nil }
`
	file, info := parseAndTypeCheck(t, "named_res.go", src)

	sigs := make(map[string]*types.Signature)
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			sigs[fn.Name.Name] = info.Defs[fn.Name].Type().(*types.Signature)
		}
	}

	namedVar := sigs["namedRes"].Results().At(0)
	unnamedVar := sigs["unnamedRes"].Results().At(0)
	blankVar := sigs["blankRes"].Results().At(0)

	if !failclosedast.HasPermissiveNamedResult(sigs["namedRes"], map[*types.Var]bool{namedVar: true}) {
		t.Fatal("named result in permissiveVars must return true")
	}
	if failclosedast.HasPermissiveNamedResult(sigs["namedRes"], map[*types.Var]bool{unnamedVar: true}) {
		t.Fatal("unrelated var in permissiveVars must return false")
	}
	if failclosedast.HasPermissiveNamedResult(sigs["unnamedRes"], map[*types.Var]bool{unnamedVar: true}) {
		t.Fatal("unnamed result variable must be ignored")
	}
	if failclosedast.HasPermissiveNamedResult(sigs["blankRes"], map[*types.Var]bool{blankVar: true}) {
		t.Fatal("blank _ result variable must be ignored")
	}
	if failclosedast.HasPermissiveNamedResult(nil, map[*types.Var]bool{namedVar: true}) {
		t.Fatal("nil sig must return false")
	}
	if failclosedast.HasPermissiveNamedResult(sigs["namedRes"], nil) {
		t.Fatal("empty permissiveVars must return false")
	}
}
