package hashes

import (
	"io"
	"reflect"
)

//xops:canonicalhash
type ReassignAliasPlan struct {
	Host string
	Port int
}

// WriteCanonical 故意重赋 alias 指向伪造零值后再条件覆盖为 p，必须拦截（H7）。
func (p *ReassignAliasPlan) WriteCanonical(w io.Writer) { // want "WriteCanonical 未覆盖字段 Host" "WriteCanonical 未覆盖字段 Port"
	alias := &ReassignAliasPlan{}
	_, _ = io.WriteString(w, alias.Host)
	_ = alias.Port
	if w == nil {
		alias = p
	}
	_ = alias
}

//xops:canonicalhash
type IndirectReflectPlan struct {
	Name string
}

func indirectReflectHelper(v any) {
	_ = reflect.ValueOf(v) // want "WriteCanonical 禁止使用 reflect"
}

func (p *IndirectReflectPlan) WriteCanonical(w io.Writer) {
	_, _ = io.WriteString(w, p.Name)
	fn := indirectReflectHelper
	fn(p)
}

//xops:canonicalhash
type MethodExprPlan struct {
	A string
	B string
}

func (p *MethodExprPlan) writeB(w io.Writer) {
	_, _ = io.WriteString(w, p.B)
}

// WriteCanonical 验证通过方法表达式 (*MethodExprPlan).writeB(p, w) 覆盖字段 B 合法通过（M9）。
func (p *MethodExprPlan) WriteCanonical(w io.Writer) {
	_, _ = io.WriteString(w, p.A)
	(*MethodExprPlan).writeB(p, w)
}

//xops:canonicalhash
type RedeclAliasPlan struct {
	Host string
	Port int
}

// WriteCanonical 验证同块 var 声明后多变量 := 重声明别名（单次写入）能正确解析并覆盖字段，且单键 range 不崩溃。
func (p *RedeclAliasPlan) WriteCanonical(w io.Writer) {
	var alias *RedeclAliasPlan
	alias, tmp := p, 1
	for k := range []int{tmp} {
		_ = k
	}
	_, _ = io.WriteString(w, alias.Host)
	if alias.Port > 0 {
		_, _ = io.WriteString(w, "port")
	}
}

//xops:canonicalhash
type RedeclMultiWriteAliasPlan struct {
	Host string
}

// WriteCanonical 验证多变量 := 重写已有别名（累计 2 次写入）不得被视为不可变别名。
func (p *RedeclMultiWriteAliasPlan) WriteCanonical(w io.Writer) { // want "WriteCanonical 未覆盖字段 Host"
	alias := &RedeclMultiWriteAliasPlan{}
	_, _ = io.WriteString(w, alias.Host)
	alias, tmp := p, 1
	_, _ = alias, tmp
}
