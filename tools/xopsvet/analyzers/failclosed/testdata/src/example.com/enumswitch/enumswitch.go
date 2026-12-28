package enumswitch

import (
	"errors"

	"example.com/zerocheck"
)

var errUnsupported = errors.New("unsupported")

//xops:failclosed
type RequestTTYMode uint8 // want RequestTTYMode:"failclosedenum"

const (
	RequestTTYUnset RequestTTYMode = iota
	RequestTTYAuto
	RequestTTYForce
	RequestTTYNever
)

//xops:failclosed
type PolicyProfile uint8 // want PolicyProfile:"failclosedenum"

const (
	PolicyProfileUnknown PolicyProfile = iota
	PolicyProfileStandard
	PolicyProfileStrict
)

func (p PolicyProfile) IsValid() bool {
	return p == PolicyProfileStandard || p == PolicyProfileStrict
}

//xops:failclosed
type LaunchDialect uint8 // want LaunchDialect:"failclosedenum"

const (
	LaunchDialectUnknown LaunchDialect = iota
	LaunchDialectPOSIX
	LaunchDialectPowerShell
	LaunchDialectCmd
)

//xops:failclosed
type Verdict uint8 // want Verdict:"failclosedenum"

const (
	VerdictDeny Verdict = iota
	VerdictAllow
)

type PlainMode uint8

const (
	PlainModeZero PlainMode = iota
	PlainModeOne
)

type EvalResult struct {
	Allowed bool
	Denied  bool
	Err     error
}

type DenyErr *int

// BadDefaultTrue 验证 default 返回 true 放行被拦截。
func BadDefaultTrue(m RequestTTYMode) bool {
	switch m {
	case RequestTTYNever:
		return false
	default:
		return true // want "failclosed: //xops:failclosed 枚举 RequestTTYMode 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

// IsUnsupportedPrivilegeDialect 验证否定谓词 default 返回 false（fail-open 黑名单）被拦截。
func IsUnsupportedPrivilegeDialect(d LaunchDialect) bool {
	switch d {
	case LaunchDialectCmd:
		return true
	default:
		return false // want "failclosed: //xops:failclosed 枚举 LaunchDialect 的否定谓词 switch default 分支禁止返回 false（fail-open 黑名单）"
	}
}

// BadDefaultPermissiveIdent 验证 default 返回放行枚举常量被拦截。
func BadDefaultPermissiveIdent(v Verdict) Verdict {
	switch v {
	case VerdictDeny:
		return VerdictDeny
	default:
		return VerdictAllow // want "failclosed: //xops:failclosed 枚举 Verdict 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

// BadDefaultAssign 验证 default 赋值放行值被拦截。
func BadDefaultAssign(m RequestTTYMode) bool {
	allowed := false
	switch m {
	case RequestTTYNever:
		allowed = false
	default:
		allowed = true // want "failclosed: //xops:failclosed 枚举 RequestTTYMode 的 switch default 分支禁止赋值放行值（fail-open）"
	}
	return allowed
}

// BadDefaultStruct 验证 default 返回含放行字段的结构体字面量被拦截。
func BadDefaultStruct(p PolicyProfile) EvalResult {
	switch p {
	case PolicyProfileStrict:
		return EvalResult{Allowed: false}
	default:
		return EvalResult{Allowed: true} // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

// BadDefaultBareNilError 验证 default 直接返回 nil error 且无显式拒绝值被拦截。
func BadDefaultBareNilError(p PolicyProfile) error {
	switch p {
	case PolicyProfileStrict:
		return errUnsupported
	default:
		return nil // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回 nil error 且无显式拒绝值"
	}
}

// IsUnsupportedFallthrough 验证无 default 的否定谓词 fallthrough 返回 false 被拦截。
func IsUnsupportedFallthrough(d LaunchDialect) bool {
	switch d {
	case LaunchDialectCmd:
		return true
	}
	return false // want "failclosed: //xops:failclosed 枚举 LaunchDialect 的否定谓词 switch default 分支禁止返回 false（fail-open 黑名单）"
}

// BadFallthroughTrue 验证无 default 的 fallthrough 返回 true 被拦截。
func BadFallthroughTrue(p PolicyProfile) bool {
	switch p {
	case PolicyProfileStrict:
		return false
	}
	return true // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回放行值（fail-open）"
}

// BadFallthroughNilError 验证无 default 的 fallthrough 返回 nil error 被拦截。
func BadFallthroughNilError(p PolicyProfile) error {
	switch p {
	case PolicyProfileStrict:
		return errUnsupported
	}
	return nil // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回 nil error 且无显式拒绝值"
}

// BadMissingCaseNoFailClosedDefault 验证缺分支且无 fail-closed 回退的返回型 switch 被拦截。
func BadMissingCaseNoFailClosedDefault(p PolicyProfile) string {
	switch p { // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的返回型 switch 缺少分支 PolicyProfileStandard 且无 fail-closed default 分支"
	case PolicyProfileStrict:
		return "strict"
	}
	return "standard"
}

// GoodAllowlistDefaultFalse 合法白名单（default 返回 false）。
func GoodAllowlistDefaultFalse(m RequestTTYMode) bool {
	switch m {
	case RequestTTYAuto, RequestTTYForce:
		return true
	default:
		return false
	}
}

// GoodAllowlistFallthroughFalse 合法白名单（无 default，fallthrough 返回 false）。
func GoodAllowlistFallthroughFalse(p PolicyProfile) bool {
	switch p {
	case PolicyProfileStrict:
		return true
	}
	return false
}

// IsUnsupportedPrivilegeDialectOK 合法否定谓词白名单（default 返回 true 拒绝未知方言）。
func IsUnsupportedPrivilegeDialectOK(d LaunchDialect) bool {
	switch d {
	case LaunchDialectPOSIX, LaunchDialectPowerShell:
		return false
	default:
		return true
	}
}

// GoodDefaultError 合法 default 返回非 nil error（即使伴随 bool true）。
func GoodDefaultError(p PolicyProfile) (bool, error) {
	switch p {
	case PolicyProfileStandard:
		return false, nil
	case PolicyProfileStrict:
		return true, nil
	default:
		return true, errUnsupported
	}
}

// GoodDefaultFailClosedAssign 合法 default 写入 fail-closed 标记字段。
func GoodDefaultFailClosedAssign(p PolicyProfile) bool {
	failed := false
	switch p {
	case PolicyProfileStandard, PolicyProfileStrict:
		failed = false
	default:
		failed = true
	}
	return failed
}

// GoodPreValidatedTag 合法：前置 IsValid 守卫后全量穷举。
func GoodPreValidatedTag(p PolicyProfile) bool {
	if !p.IsValid() {
		return false
	}
	switch p {
	case PolicyProfileStandard:
		return true
	case PolicyProfileStrict:
		return true
	default:
		return true
	}
}

// GoodPlainEnumIgnored 非 //xops:failclosed 枚举不受限。
func GoodPlainEnumIgnored(m PlainMode) bool {
	switch m {
	case PlainModeOne:
		return false
	default:
		return true
	}
}

// BadCrossPkgEnumDefault 验证跨包导入的 //xops:failclosed 枚举在 default 返回放行值时同样被拦截。
func BadCrossPkgEnumDefault(v zerocheck.Verdict) bool {
	switch v {
	case zerocheck.VerdictDeny:
		return false
	default:
		return true // want "failclosed: //xops:failclosed 枚举 zerocheck.Verdict 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

// Slice 4 回归用例（修前漏报转命中）：typed-nil、new(...)、any(...) 与同块 := 重声明。
func BadDefaultTypedNilError(p PolicyProfile) error {
	switch p {
	case PolicyProfileStrict:
		return errUnsupported
	default:
		return error(nil) // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回 nil error 且无显式拒绝值"
	}
}

func BadDefaultTrueWithTypedNil(p PolicyProfile) (bool, error) {
	switch p {
	case PolicyProfileStrict:
		return false, errUnsupported
	default:
		return true, error(nil) // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

func BadDefaultDenyErrNil(p PolicyProfile) (DenyErr, error) {
	switch p {
	case PolicyProfileStrict:
		return nil, errUnsupported
	default:
		return DenyErr(nil), nil // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回 nil error 且无显式拒绝值"
	}
}

func BadDefaultNewTrue(m RequestTTYMode) *bool {
	switch m {
	case RequestTTYNever:
		return new(false)
	default:
		return new(true) // want "failclosed: //xops:failclosed 枚举 RequestTTYMode 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

func BadDefaultNewVerdictAllow(v Verdict) *Verdict {
	switch v {
	case VerdictDeny:
		return new(VerdictDeny)
	default:
		return new(VerdictAllow) // want "failclosed: //xops:failclosed 枚举 Verdict 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

func BadDefaultNewEvalResultAllow(p PolicyProfile) *EvalResult {
	switch p {
	case PolicyProfileStrict:
		return new(EvalResult{Allowed: false})
	default:
		return new(EvalResult{Allowed: true}) // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

func BadDefaultAnyTrue(m RequestTTYMode) any {
	switch m {
	case RequestTTYNever:
		return false
	default:
		return any(true) // want "failclosed: //xops:failclosed 枚举 RequestTTYMode 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

func BadDefaultAnyVerdictAllow(v Verdict) any {
	switch v {
	case VerdictDeny:
		return VerdictDeny
	default:
		return any(VerdictAllow) // want "failclosed: //xops:failclosed 枚举 Verdict 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

func BadDefaultRedeclVar(m RequestTTYMode) bool {
	switch m {
	case RequestTTYNever:
		return false
	default:
		ok := false
		ok, tmp := true, 1 // want "failclosed: //xops:failclosed 枚举 RequestTTYMode 的 switch default 分支禁止赋值放行值（fail-open）"
		_ = tmp
		return ok // want "failclosed: //xops:failclosed 枚举 RequestTTYMode 的 switch default 分支禁止返回放行值（fail-open）"
	}
}

// Slice 4 回归用例（修前误报转放行）：复合字面量字段级拒绝、new(VerdictDeny)、错误构造字段与 *failed = true。
func GoodDefaultEvalResultAllowedFalse(p PolicyProfile) (EvalResult, error) {
	switch p {
	case PolicyProfileStandard:
		return EvalResult{Allowed: true}, nil
	default:
		return EvalResult{Allowed: false}, nil
	}
}

func GoodDefaultEvalResultDeniedTrue(p PolicyProfile) (EvalResult, error) {
	switch p {
	case PolicyProfileStandard:
		return EvalResult{Allowed: true}, nil
	default:
		return EvalResult{Denied: true}, nil
	}
}

func GoodDefaultNewVerdictDeny(v Verdict) (*Verdict, error) {
	switch v {
	case VerdictAllow:
		return new(VerdictAllow), nil
	default:
		return new(VerdictDeny), nil
	}
}

func GoodDefaultEvalResultErr(p PolicyProfile) (EvalResult, error) {
	switch p {
	case PolicyProfileStandard:
		return EvalResult{Allowed: true}, nil
	default:
		return EvalResult{Err: errors.New("denied")}, nil
	}
}

func GoodDefaultDerefFailedAssign(p PolicyProfile, failed *bool) {
	switch p {
	case PolicyProfileStandard, PolicyProfileStrict:
		*failed = false
	default:
		*failed = true
	}
}

// Slice 4 防回归测试：FuncLit IIFE 不得被误判为 fail-closed error 调用；failedPtr = new(true) 合法放行。
func BadDefaultFuncLitIIFEWithNilErr(p PolicyProfile) (any, error) {
	switch p {
	case PolicyProfileStrict:
		return VerdictDeny, nil
	default:
		return func() error { return nil }(), nil // want "failclosed: //xops:failclosed 枚举 PolicyProfile 的 switch default 分支禁止返回 nil error 且无显式拒绝值"
	}
}

func GoodDefaultFailedPtrNewTrue(p PolicyProfile) *bool {
	var failedPtr *bool
	switch p {
	case PolicyProfileStandard, PolicyProfileStrict:
		failedPtr = new(false)
	default:
		failedPtr = new(true)
	}
	return failedPtr
}
