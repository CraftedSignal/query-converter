package spl

import (
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// The writer's forms of functions SPL does not have are read back as the
// functions. Each form is made once, by writing the function for stand-in
// arguments and reading the text; an expression that is the form, up to the
// arguments, is the call. A new form needs only its line in emulations.

// emulation is one function the writer emulates. params says what each
// argument is: any expression (x), a literal text (s) or a whole number (i).
// split with a position and extractjson are not here: the reader has an element
// and a member of JSON text for those forms, which mean the same.
type emulation struct {
	native string
	fn     string
	member string
	params string
	// test marks a function that is a test: its form is the one a condition
	// is written in.
	test bool
}

var emulations = []emulation{
	{native: "parse_url", params: "x"},
	{native: "parse_url", member: "Scheme", params: "x"},
	{native: "parse_url", member: "Host", params: "x"},
	{native: "parse_url", member: "Port", params: "x"},
	{native: "parse_url", member: "Path", params: "x"},
	{native: "parse_path", member: "Filename", params: "x"},
	{native: "parse_path", member: "DirectoryPath", params: "x"},
	{native: "parse_path", member: "Extension", params: "x"},
	{native: "trim", params: "sx"},
	{native: "trim_start", params: "sx"},
	{native: "trim_end", params: "sx"},
	{native: "bin_at", params: "xix"},
	{native: "ingestion_time", params: ""},
	{native: "parse_version", params: "x"},
	{fn: plan.FnIndexOf, params: "xs"},
	{fn: plan.FnArrayIndexOf, params: "xx"},
	{fn: plan.FnArrayIndexOf, params: "xs"},
	{fn: plan.FnToBool, params: "x"},
	{fn: plan.FnBagKeys, params: "x"},
	{fn: plan.FnHasAny, params: "xx", test: true},
	{fn: plan.FnHasAll, params: "xx", test: true},
	{native: "set_intersect", params: "xx"},
	{native: "set_difference", params: "xx"},
	{native: "geo_distance_2points", params: "xxxx"},
}

const (
	standIn       = "zzarg"
	standInNumber = 970000
	standOut      = "zzout"
)

var standInText = regexp.MustCompile(standIn + `([0-9])zz`)

// template is the expression the reader gives for an emulation.
type template struct {
	emulation
	form plan.Expr
	size int
	// mark is text a query that holds the form has.
	mark string
}

// call builds the emulated function for the arguments.
func (e emulation) call(args []plan.Expr, at plan.Span) plan.Expr {
	call := &plan.Call{Span: at, Native: e.native, Lang: plan.KQL, Args: args}
	if e.fn != "" {
		call = &plan.Call{Span: at, Fn: e.fn, Args: args}
	}
	if e.member != "" {
		return &plan.Index{Span: at, X: call, Key: plan.Str(e.member)}
	}
	return call
}

// standIns gives the arguments a form is made for.
func (e emulation) standIns() []plan.Expr {
	args := make([]plan.Expr, len(e.params))
	for i, kind := range e.params {
		name := standIn + strconv.Itoa(i) + "zz"
		switch kind {
		case 's':
			args[i] = plan.Str(name)
		case 'i':
			args[i] = &plan.Lit{Kind: plan.Int, Text: strconv.Itoa(standInNumber + i)}
		default:
			args[i] = plan.F(name)
		}
	}
	return args
}

// written reads what the writer makes of an expression assigned to a field.
func written(value plan.Expr, test bool) plan.Expr {
	var step plan.Stage = &plan.Extend{Sets: []plan.Assign{{Name: standOut, Value: value}}}
	if test {
		step = &plan.Filter{Cond: value}
	}
	q := &plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{
		Source: &plan.Source{Kind: plan.SourceNone},
		Stages: []plan.Stage{step},
	}}
	out := Write(q)
	if out.Text == "" || out.Lossy() {
		return nil
	}
	back := read(out.Text, false)
	if back.Root == nil {
		return nil
	}
	for _, st := range back.Root.Stages {
		if f, ok := st.(*plan.Filter); ok && test {
			return f.Cond
		}
		if x, ok := st.(*plan.Extend); ok {
			for _, set := range x.Sets {
				if set.Name == standOut {
					return set.Value
				}
			}
		}
	}
	return nil
}

// templates is set in init: making a form reads text, which is what uses them.
var templates func() []template

func init() { templates = sync.OnceValue(makeTemplates) }

func makeTemplates() []template {
	var out []template
	for _, e := range emulations {
		form := written(e.call(e.standIns(), plan.Span{}), e.test)
		if form == nil {
			continue
		}
		t := template{emulation: e, form: form}
		plan.Walk(form, func(x plan.Expr) {
			t.size++
			if c, ok := x.(*plan.Call); ok && c.Native != "" && t.mark == "" {
				t.mark = strings.ToLower(c.Native)
			}
		})
		out = append(out, t)
	}
	// The larger forms hold the smaller ones.
	slices.SortStableFunc(out, func(a, b template) int { return b.size - a.size })
	return out
}

// emulated reads the writer's forms of other languages' functions as them.
func emulated(q *plan.Query) {
	text := strings.ToLower(q.Text)
	if strings.Contains(q.Text, notTerm) {
		q.Root = plan.MapPipeline(q.Root, addressTest)
	}
	for _, t := range templates() {
		if !strings.Contains(text, t.mark) {
			continue
		}
		q.Root = plan.MapPipeline(q.Root, func(e plan.Expr) plan.Expr {
			if out, ok := t.match(e); ok {
				return out
			}
			return e
		})
	}
}

// match gives the call e is the form of. The call is written and read once
// more: only what gives e again is the call.
func (t template) match(e plan.Expr) (plan.Expr, bool) {
	bound := map[int]plan.Expr{}
	if !unify(reflect.ValueOf(t.form), reflect.ValueOf(e), bound) || len(bound) != len(t.params) {
		return nil, false
	}
	// A literal stands in the form as it is, or quoted for an expression.
	for _, quoted := range []bool{false, true} {
		args := make([]plan.Expr, len(t.params))
		for i, kind := range t.params {
			args[i] = bound[i]
			if l, ok := bound[i].(*plan.Lit); ok && kind == 's' && quoted {
				args[i] = plan.Str(unquoted.ReplaceAllString(l.Text, "$1"))
			}
		}
		out := t.call(args, e.Pos())
		again := written(out, t.test)
		if again != nil && plan.DumpExpr(again) == plan.DumpExpr(e) {
			return out, true
		}
	}
	return nil, false
}

var unquoted = regexp.MustCompile(`\\([^0-9A-Za-z])`)

var (
	spanType = reflect.TypeOf(plan.Span{})
	exprType = reflect.TypeOf((*plan.Expr)(nil)).Elem()
)

// unify reports whether got is the form, and collects the arguments.
func unify(form, got reflect.Value, bound map[int]plan.Expr) bool {
	if form.Kind() == reflect.Interface {
		form = form.Elem()
	}
	if got.Kind() == reflect.Interface {
		got = got.Elem()
	}
	if !form.IsValid() || !got.IsValid() {
		return form.IsValid() == got.IsValid()
	}
	bind := func(i int, x plan.Expr) bool {
		if old, ok := bound[i]; ok {
			return plan.DumpExpr(old) == plan.DumpExpr(x)
		}
		bound[i] = x
		return true
	}
	if form.CanInterface() {
		switch f := form.Interface().(type) {
		case *plan.Field:
			if m := standInText.FindStringSubmatch(f.Name); m != nil && m[0] == f.Name {
				i, _ := strconv.Atoi(m[1])
				x, ok := got.Interface().(plan.Expr)
				return ok && bind(i, x)
			}
		case *plan.Lit:
			x, ok := got.Interface().(*plan.Lit)
			if !ok {
				return false
			}
			if n, err := strconv.Atoi(f.Text); err == nil && f.Kind == plan.Int && n >= standInNumber && n < standInNumber+10 {
				return x.Kind == plan.Int && bind(n-standInNumber, x)
			}
			if standInText.MatchString(f.Text) {
				return x.Kind == f.Kind && unifyText(f.Text, x.Text, bound, bind)
			}
		}
	}
	if form.Type() != got.Type() {
		return false
	}
	switch form.Kind() {
	case reflect.Pointer:
		if form.IsNil() || got.IsNil() {
			return form.IsNil() == got.IsNil()
		}
		return unify(form.Elem(), got.Elem(), bound)
	case reflect.Struct:
		for i := range form.NumField() {
			if form.Type().Field(i).Type == spanType || !form.Type().Field(i).IsExported() {
				continue
			}
			if !unify(form.Field(i), got.Field(i), bound) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if form.Len() != got.Len() {
			return false
		}
		for i := range form.Len() {
			if !unify(form.Index(i), got.Index(i), bound) {
				return false
			}
		}
		return true
	case reflect.String:
		if standInText.MatchString(form.String()) {
			return unifyText(form.String(), got.String(), bound, bind)
		}
	}
	return form.Comparable() && form.Equal(got)
}

// unifyText matches a text that holds stand-in literals. The argument is the
// text found, or what it quotes in a regular expression.
func unifyText(form, got string, bound map[int]plan.Expr, bind func(int, plan.Expr) bool) bool {
	var pattern strings.Builder
	var args []int
	last := 0
	for _, m := range standInText.FindAllStringSubmatchIndex(form, -1) {
		i, _ := strconv.Atoi(form[m[2]:m[3]])
		args = append(args, i)
		pattern.WriteString(regexp.QuoteMeta(form[last:m[0]]) + `([\s\S]*?)`)
		last = m[1]
	}
	pattern.WriteString(regexp.QuoteMeta(form[last:]))
	found := regexp.MustCompile("^" + pattern.String() + "$").FindStringSubmatch(got)
	if found == nil {
		return false
	}
	for n, i := range args {
		if !bind(i, plan.Str(found[n+1])) {
			return false
		}
	}
	return true
}

// addressTest reads the writer's test for one of several addresses, or
// prefixes of them, as the function it was written for.
func addressTest(e plan.Expr) plan.Expr {
	m, ok := e.(*plan.Match)
	if !ok || m.Kind != plan.Regex || m.CI {
		return e
	}
	pattern, ok := stringLit(m.Pattern)
	if !ok {
		return e
	}
	before, after := "(^|"+notTerm+")(?:", ")($|"+notTerm+")"
	rest, a := strings.CutPrefix(pattern, before)
	rest, b := strings.CutSuffix(rest, after)
	if !a || !b {
		return e
	}
	// An alternative ends where a bar stands outside the groups.
	var values []plan.Expr
	prefix, depth, from := false, 0, 0
	for i := 0; i <= len(rest); i++ {
		if i < len(rest) {
			switch rest[i] {
			case '(':
				depth++
			case ')':
				depth--
			case '\\':
				i++
				continue
			}
			if rest[i] != '|' || depth > 0 {
				continue
			}
		}
		alternative := rest[from:i]
		from = i + 1
		quoted, _, _ := strings.Cut(alternative, "(")
		value := unquoted.ReplaceAllString(quoted, "$1")
		tail, known := addressRest(value, true)
		if !known || regexp.QuoteMeta(value)+tail != alternative {
			return e
		}
		prefix = prefix || strings.HasSuffix(value, ".")
		values = append(values, plan.Str(value))
	}
	name, args := "has_any_ipv4", []plan.Expr{m.X}
	if prefix {
		name = "has_any_ipv4_prefix"
	}
	if len(values) == 1 {
		args = append(args, values[0])
	} else {
		args = append(args, &plan.Call{Span: m.Span, Fn: plan.FnArray, Args: values})
	}
	return &plan.Call{Span: m.Span, Native: name, Lang: plan.KQL, Args: args}
}
