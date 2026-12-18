package converter

import (
	"container/heap"
	"fmt"
	"strings"
	"unicode"
)

// scalarExpr is a typed expression tree. Every input token is consumed; source
// expression text is never pasted into a different language's output.
type scalarExpr struct {
	kind, text string
	args       []*scalarExpr
	valueType  scalarType
	language   string
	flatField  bool
	// Canonical floor keeps the numeric type of KQL bin/floor's unit argument.
	// Its value is always one, but a real unit can promote an integer input.
	roundToType string
}

// scalarType describes facts established by literals, operator contracts, or
// parser-owned earlier bindings. Empty kind is unknown, never an assumed type.
type scalarType struct {
	kind     string
	nullable bool
}
type fieldAssignment struct {
	field string
	value *scalarExpr
}
type aggregateTerm struct{ function, field, column, empty string }

type scalarParser struct {
	text, language string
	pos            int
	token, value   string
	failed         bool
	special        bool
	// Optional for the owned snapshot consumer; ordinary parsing retains its
	// existing path. The consumer additionally bounds the resulting AST depth.
	depth, maxDepth int
	resource        bool
}

func parseScalar(text, language string) (*scalarExpr, bool) {
	return parseTypedScalar(text, language, nil)
}
func parseTypedScalar(text, language string, lookup func(string) scalarType) (*scalarExpr, bool) {
	p := scalarParser{text: text, language: language}
	p.next()
	x := p.expression(0)
	if p.failed || p.token != "" || x == nil {
		return nil, false
	}
	inferScalar(x, language, lookup)
	return normalizeScalar(x), true
}
func parseAggregateScalar(text string) (*scalarExpr, bool) {
	p := scalarParser{text: text, language: "kql", special: true}
	p.next()
	x := p.expression(0)
	return x, !p.failed && p.token == "" && x != nil
}
func (p *scalarParser) next() {
	for p.pos < len(p.text) && unicode.IsSpace(rune(p.text[p.pos])) {
		p.pos++
	}
	p.token, p.value = "", ""
	if p.pos == len(p.text) {
		return
	}
	start := p.pos
	c := p.text[p.pos]
	p.pos++
	verbatim := false
	if c == '@' && p.language == "kql" && p.pos < len(p.text) && (p.text[p.pos] == '"' || p.text[p.pos] == '\'') {
		verbatim, c = true, p.text[p.pos]
		p.pos++
	}
	if c == '[' && p.language == "kql" {
		p.next()
		if p.token != "string" {
			p.failed = true
			return
		}
		value := p.value
		for p.pos < len(p.text) && unicode.IsSpace(rune(p.text[p.pos])) {
			p.pos++
		}
		if p.pos == len(p.text) || p.text[p.pos] != ']' {
			p.failed = true
			return
		}
		p.pos++
		p.token, p.value = "flat-field", value
		return
	}
	if c == '=' && p.pos < len(p.text) && p.text[p.pos] == '=' {
		p.pos++
		p.token, p.value = "==", "=="
		return
	}
	if strings.ContainsRune("()+-*/%,", rune(c)) || c == '.' && !(p.pos < len(p.text) && p.text[p.pos] >= '0' && p.text[p.pos] <= '9') {
		p.token, p.value = string(c), string(c)
		return
	}
	if c == '"' || c == '\'' {
		var value strings.Builder
		for {
			closed := false
			for p.pos < len(p.text) {
				x := p.text[p.pos]
				p.pos++
				if x == c {
					// Doubled quotes escape only in KQL verbatim strings.
					// Ordinary KQL touching literals concatenate instead.
					if (p.language != "kql" || verbatim) && p.pos < len(p.text) && p.text[p.pos] == c {
						value.WriteByte(c)
						p.pos++
						continue
					}
					closed = true
					break
				}
				if x == '\\' && !verbatim {
					if p.pos == len(p.text) {
						break
					}
					x = p.text[p.pos]
					p.pos++
					switch x {
					case '\\', '"', '\'':
					case 'n':
						x = '\n'
					case 'r':
						x = '\r'
					case 't':
						x = '\t'
					default:
						p.failed = true
					}
				}
				value.WriteByte(x)
			}
			if !closed {
				p.failed = true
				break
			}
			if p.language != "kql" {
				break
			}
			for p.pos < len(p.text) && unicode.IsSpace(rune(p.text[p.pos])) {
				p.pos++
			}
			verbatim = false
			if p.pos+1 < len(p.text) && p.text[p.pos] == '@' && (p.text[p.pos+1] == '"' || p.text[p.pos+1] == '\'') {
				verbatim = true
				p.pos++
			}
			if p.pos == len(p.text) || (p.text[p.pos] != '"' && p.text[p.pos] != '\'') {
				break
			}
			c = p.text[p.pos]
			p.pos++
		}
		p.token = "string"
		p.value = value.String()
		if c == '\'' && p.language == "spl" {
			p.token = "flat-field"
		}
		p.failed = p.failed || strings.ContainsFunc(p.value, unicode.IsControl)
		return
	}
	if c >= '0' && c <= '9' || c == '.' {
		for p.pos < len(p.text) {
			x := p.text[p.pos]
			if x >= '0' && x <= '9' || x == '.' || x == 'e' || x == 'E' || (x == '+' || x == '-') && (p.text[p.pos-1] == 'e' || p.text[p.pos-1] == 'E') {
				p.pos++
				continue
			}
			break
		}
		p.token = "number"
		p.value = p.text[start:p.pos]
		if _, ok := decimalKey(p.value); !ok {
			p.failed = true
		}
		if p.language == "spl" && strings.ContainsAny(p.value, "eE") {
			p.failed = true
		}
		return
	}
	if c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
		for p.pos < len(p.text) {
			x := p.text[p.pos]
			if x == '_' || x >= 'A' && x <= 'Z' || x >= 'a' && x <= 'z' || x >= '0' && x <= '9' || x == '.' && p.language == "kql" {
				p.pos++
				continue
			}
			break
		}
		p.token = "field"
		p.value = p.text[start:p.pos]
		return
	}
	p.failed = true
	p.token = "invalid"
}
func scalarPrecedence(token string) int {
	switch token {
	case "==":
		return 1
	case ".":
		return 2
	case "+", "-":
		return 3
	case "*":
		return 4
	}
	return 0
}
func (p *scalarParser) expression(min int) *scalarExpr {
	p.depth++
	defer func() { p.depth-- }()
	if p.maxDepth > 0 && p.depth > p.maxDepth {
		p.failed, p.resource = true, true
		return nil
	}
	var left *scalarExpr
	token, value := p.token, p.value
	p.next()
	switch token {
	case "number", "string":
		left = &scalarExpr{kind: token, text: value}
	case "field", "flat-field":
		left = &scalarExpr{kind: "field", text: value, flatField: token == "flat-field"}
		if p.token == "(" {
			p.next()
			args := []*scalarExpr{}
			if p.token != ")" {
				for {
					args = append(args, p.expression(1))
					if p.token != "," {
						break
					}
					p.next()
				}
			}
			if p.token != ")" {
				p.failed = true
				return nil
			}
			p.next()
			name := value
			if p.language == "spl" {
				name = strings.ToLower(name)
			}
			if name == "true" || name == "false" {
				if len(args) != 0 || p.language != "spl" {
					p.failed = true
				}
				left = &scalarExpr{kind: "bool", text: name}
				break
			}
			canonical := map[string]string{"tolower": "lower", "toupper": "upper", "strlen": "length", "abs": "abs", "floor": "floor", "ceiling": "ceil", "strcat": "concat"}[name]
			roundToType := ""
			if p.language == "spl" {
				canonical = map[string]string{"lower": "lower", "upper": "upper", "len": "length", "abs": "abs", "floor": "floor", "ceil": "ceil"}[name]
			}
			// Kusto floor is an alias of bin(value, roundTo), not SPL's
			// one-argument floor. Only the exact numeric unit-step maps here.
			if p.language == "kql" && (name == "floor" || name == "bin") {
				if len(args) != 2 || args[1] == nil || args[1].kind != "number" {
					p.failed = true
				} else {
					roundToType = "long"
					if strings.ContainsAny(args[1].text, ".eE") {
						roundToType = "real"
					}
					key, ok := decimalKey(args[1].text)
					one, _ := decimalKey("1")
					if !ok || key != one {
						p.failed = true
					}
				}
				canonical = "floor"
				if len(args) == 2 {
					args = args[:1]
				}
			}
			arity := 1
			if name == "coalesce" {
				canonical = "coalesce"
				arity = 2
			}
			if p.special {
				switch name {
				case "iff":
					canonical = name
					arity = 3
				case "countif", "isnotnull", "real", "sum", "avg":
					canonical = name
				}
			}
			if canonical == "" || canonical != "concat" && len(args) != arity || canonical == "concat" && (len(args) < 1 || len(args) > 64) {
				p.failed = true
			}
			left = &scalarExpr{kind: "call", text: canonical, args: args, roundToType: roundToType}
		} else if token == "field" && (value == "true" || value == "false") && p.language == "kql" {
			left = &scalarExpr{kind: "bool", text: value}
		} else if token == "field" && value == "null" {
			if !p.special {
				p.failed = true
			}
			left = &scalarExpr{kind: "null"}
		}
	case "+", "-":
		left = &scalarExpr{kind: "unary", text: token, args: []*scalarExpr{p.expression(5)}}
	case "(":
		left = p.expression(1)
		if p.token != ")" {
			p.failed = true
			return nil
		}
		p.next()
	default:
		p.failed = true
		return nil
	}
	for !p.failed {
		prec := scalarPrecedence(p.token)
		if prec == 0 || prec < min {
			break
		}
		op := p.token
		p.next()
		right := p.expression(prec + 1)
		if op == "." {
			left = &scalarExpr{kind: "call", text: "concat", args: []*scalarExpr{left, right}}
		} else {
			left = &scalarExpr{kind: "binary", text: op, args: []*scalarExpr{left, right}}
		}
	}
	return left
}
func emitScalar(x *scalarExpr, language string) string {
	switch x.kind {
	case "field":
		if language == "kql" && x.flatField {
			return "[" + quoted(x.text) + "]"
		}
		if language == "spl" && strings.Contains(x.text, ".") {
			return "'" + strings.ReplaceAll(x.text, "'", `\'`) + "'"
		}
		return quotedField(x.text, language)
	case "number":
		return numericLiteralFor(x.text, language)
	case "string":
		return quoted(x.text)
	case "bool":
		if language == "spl" {
			return x.text + "()"
		}
		return x.text
	case "unary":
		return "(" + x.text + emitScalar(x.args[0], language) + ")"
	case "binary":
		return "(" + emitScalar(x.args[0], language) + " " + x.text + " " + emitScalar(x.args[1], language) + ")"
	case "call":
		args := make([]string, len(x.args))
		for i, arg := range x.args {
			args[i] = emitScalar(arg, language)
		}
		if x.text == "concat" && language == "spl" {
			return "(" + strings.Join(args, " . ") + ")"
		}
		if x.text == "floor" && language == "kql" {
			if x.roundToType == "real" {
				return "bin(" + args[0] + ", 1.0)"
			}
			return "bin(" + args[0] + ", 1)"
		}
		name := x.text
		if language == "kql" {
			name = map[string]string{"lower": "tolower", "upper": "toupper", "length": "strlen", "concat": "strcat", "ceil": "ceiling", "floor": "floor", "abs": "abs"}[name]
		} else if name == "length" {
			name = "len"
		}
		return name + "(" + strings.Join(args, ", ") + ")"
	}
	panic("unrepresented scalar expression")
}
func sameScalar(a, b *scalarExpr) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.kind != b.kind || len(a.args) != len(b.args) {
		return false
	}
	if a.kind == "number" {
		x, xok := decimalKey(a.text)
		y, yok := decimalKey(b.text)
		if !xok || !yok || x != y {
			return false
		}
	} else if a.text != b.text {
		return false
	}
	for i := range a.args {
		if !sameScalar(a.args[i], b.args[i]) {
			return false
		}
	}
	return true
}
func assignmentStages(assignments []fieldAssignment, simultaneous bool) ([]queryStage, error) {
	seen := map[string]bool{}
	for _, a := range assignments {
		if !fieldName.MatchString(a.field) || (simultaneous && seen[a.field]) || a.value == nil || !portableScalar(a.value) {
			return nil, fmt.Errorf("Assignment destinations must be distinct typed fields.")
		}
		seen[a.field] = true
	}
	ordered := []queryStage{}
	if !simultaneous {
		for _, a := range assignments {
			ordered = append(ordered, queryStage{kind: "assign", assignments: []fieldAssignment{a}})
		}
		return ordered, nil
	}
	indexes := map[string]int{}
	for i, a := range assignments {
		indexes[a.field] = i
	}
	edges := make([][]int, len(assignments))
	indegree := make([]int, len(assignments))
	for i, a := range assignments {
		reads := map[int]bool{}
		var visit func(*scalarExpr)
		visit = func(x *scalarExpr) {
			if x.kind == "field" {
				if j, ok := indexes[x.text]; ok && j != i {
					reads[j] = true
				}
			}
			for _, arg := range x.args {
				visit(arg)
			}
		}
		visit(a.value)
		for j := range reads {
			edges[i] = append(edges[i], j)
			indegree[j]++
		}
	}
	ready := &assignmentHeap{}
	for i, n := range indegree {
		if n == 0 {
			heap.Push(ready, i)
		}
	}
	for ready.Len() > 0 {
		i := heap.Pop(ready).(int)
		ordered = append(ordered, queryStage{kind: "assign", assignments: []fieldAssignment{assignments[i]}})
		for _, j := range edges[i] {
			indegree[j]--
			if indegree[j] == 0 {
				heap.Push(ready, j)
			}
		}
	}
	if len(ordered) != len(assignments) {
		return []queryStage{{kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: append([]fieldAssignment(nil), assignments...)}}, nil
	}
	return ordered, nil
}

type assignmentHeap []int

func (h assignmentHeap) Len() int           { return len(h) }
func (h assignmentHeap) Less(i, j int) bool { return h[i] < h[j] }
func (h assignmentHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *assignmentHeap) Push(x any)        { *h = append(*h, x.(int)) }
func (h *assignmentHeap) Pop() any          { old := *h; x := old[len(old)-1]; *h = old[:len(old)-1]; return x }

func validateScalar(x *scalarExpr, target string) error {
	if x.valueType.kind == "invalid" {
		return fmt.Errorf("This scalar expression mixes incompatible backend value types.")
	}
	if target == "spl" && x.valueType.kind == "bool" {
		return fmt.Errorf("Classic SPL eval cannot assign a Boolean result without changing its type.")
	}
	if x.language == "spl" && x.valueType.kind == "bool" {
		return fmt.Errorf("Classic SPL eval cannot produce an assigned Boolean value.")
	}
	if x.kind == "call" {
		switch x.text {
		case "concat", "lower", "upper", "length":
			for _, arg := range x.args {
				if arg.valueType.kind != "string" || arg.valueType.nullable {
					return fmt.Errorf("This string computation needs proven non-null string inputs to preserve coercion and missing-value behavior.")
				}
			}
		}
	}
	if x.kind == "binary" && x.text == "+" && x.language == "spl" && x.valueType.kind == "" {
		return fmt.Errorf("SPL + needs proven numeric operands or two proven strings; these field types are unknown.")
	}
	if target == "spl" && x.kind == "field" && strings.Contains(x.text, ".") && !x.flatField {
		return fmt.Errorf("A KQL nested field path needs a structured target field mapping.")
	}
	if x.kind == "number" {
		if err := validateNumericLiteral(x.text, target); err != nil {
			return err
		}
	}
	for _, arg := range x.args {
		if err := validateScalar(arg, target); err != nil {
			return err
		}
	}
	return nil
}

// Aggregate functions are identified by parser metadata and independently
// checked against their complete scalar call, excluding conditional/opaque args.
func parseAggregate(function, field, column, expression, language string) (aggregateTerm, error) {
	function = strings.ToLower(function)
	if !fieldName.MatchString(column) {
		return aggregateTerm{}, fmt.Errorf("Aggregate output needs an explicit target field name.")
	}
	if language == "kql" && function == "" {
		if value, ok := parseAggregateScalar(expression); ok {
			if field, function, ok := nullableAggregateField(value); ok {
				return aggregateTerm{function: function, field: field, column: column, empty: "null"}, nil
			}
		}
	}
	switch function {
	case "count":
		if field != "" {
			return aggregateTerm{}, fmt.Errorf("Field-valued counts need an explicit null policy.")
		}
	case "sum", "avg", "min", "max":
		if !fieldName.MatchString(field) {
			return aggregateTerm{}, fmt.Errorf("This aggregate needs a typed scalar field.")
		}
	default:
		return aggregateTerm{}, fmt.Errorf("Aggregate %q has no matching numeric/exact aggregation policy.", function)
	}
	words := strings.Fields(expression)
	if language == "spl" {
		for i, word := range words {
			if strings.EqualFold(word, "AS") {
				words = words[:i]
				break
			}
		}
	}
	compact := strings.Join(words, "")
	want := function + "(" + field + ")"
	if language == "spl" && function == "count" && compact == "count" {
		compact = "count()"
	}
	if compact != want {
		return aggregateTerm{}, fmt.Errorf("The aggregate argument is not the parser's plain typed field.")
	}
	empty := "null"
	if function == "avg" && language == "kql" {
		empty = "nan"
	}
	if function == "count" || function == "sum" && language == "kql" {
		empty = "zero"
	}
	return aggregateTerm{function: function, field: field, column: column, empty: empty}, nil
}
func aggregateText(a aggregateTerm, language string) string {
	function := a.function + "(" + quotedField(a.field, language) + ")"
	if a.field == "" {
		function = a.function + "()"
	}
	if language == "kql" {
		if (a.function == "sum" || a.function == "avg") && a.empty == "null" {
			field := quotedField(a.field, language)
			function = "iff(countif(isnotnull(" + field + ")) == 0, real(null), " + a.function + "(" + field + "))"
		}
		return quotedField(a.column, language) + "=" + function
	}
	if a.function == "count" {
		function = "count"
	}
	return function + " AS " + quotedField(a.column, language)
}

func portableScalar(x *scalarExpr) bool {
	if x == nil {
		return false
	}
	if x.kind == "call" {
		switch x.text {
		case "lower", "upper", "length", "concat", "abs", "floor", "ceil":
		default:
			return false
		}
	}
	if x.kind == "binary" && x.text == "==" || x.kind == "null" {
		return false
	}
	for _, arg := range x.args {
		if !portableScalar(arg) {
			return false
		}
	}
	return true
}
func scalarCall(x *scalarExpr, name string, args int) bool {
	return x != nil && x.kind == "call" && x.text == name && len(x.args) == args
}
func nullableAggregateField(x *scalarExpr) (string, string, bool) {
	if !scalarCall(x, "iff", 3) {
		return "", "", false
	}
	test, empty, sum := x.args[0], x.args[1], x.args[2]
	if test == nil || test.kind != "binary" || test.text != "==" || len(test.args) != 2 || test.args[1] == nil || test.args[1].kind != "number" || test.args[1].text != "0" || !scalarCall(test.args[0], "countif", 1) || !scalarCall(test.args[0].args[0], "isnotnull", 1) || !scalarCall(empty, "real", 1) || empty.args[0].kind != "null" || (!scalarCall(sum, "sum", 1) && !scalarCall(sum, "avg", 1)) {
		return "", "", false
	}
	field := test.args[0].args[0].args[0]
	if field.kind != "field" || sum.args[0].kind != "field" || field.text != sum.args[0].text || !fieldName.MatchString(field.text) {
		return "", "", false
	}
	return field.text, sum.text, true
}

func normalizeScalar(x *scalarExpr) *scalarExpr {
	if x == nil {
		return nil
	}
	for i, arg := range x.args {
		x.args[i] = normalizeScalar(arg)
	}
	if x.kind == "call" && x.text == "concat" {
		args := []*scalarExpr{}
		for _, arg := range x.args {
			if arg != nil && arg.kind == "call" && arg.text == "concat" {
				args = append(args, arg.args...)
			} else {
				args = append(args, arg)
			}
		}
		x.args = args
		if len(args) == 1 && args[0] != nil && args[0].valueType.kind == "string" && !args[0].valueType.nullable {
			return args[0]
		}
	}
	return x
}

func inferScalar(x *scalarExpr, language string, lookup func(string) scalarType) scalarType {
	if x == nil {
		return scalarType{kind: "invalid"}
	}
	x.language = language
	for _, a := range x.args {
		inferScalar(a, language, lookup)
	}
	t := scalarType{nullable: true}
	switch x.kind {
	case "string", "number", "bool":
		t = scalarType{kind: x.kind}
	case "field":
		if lookup != nil {
			t = lookup(x.text)
		}
	case "unary", "binary":
		t = scalarType{kind: "number"}
		for _, a := range x.args {
			if a.valueType.kind != "" && a.valueType.kind != "number" {
				t.kind = "invalid"
			}
			t.nullable = t.nullable || a.valueType.nullable
		}
		if x.kind == "binary" && x.text == "+" && language == "spl" {
			a, b := x.args[0].valueType, x.args[1].valueType
			if a.kind == "string" && b.kind == "string" {
				x.kind, x.text = "call", "concat"
				t = scalarType{kind: "string", nullable: a.nullable || b.nullable}
			} else if a.kind == "" && b.kind == "" || a.kind == "string" && b.kind == "" || a.kind == "" && b.kind == "string" {
				t = scalarType{nullable: true}
			}
		}
	case "call":
		switch x.text {
		case "lower", "upper", "length":
			t = scalarType{kind: "string", nullable: language == "spl" && x.args[0].valueType.nullable}
			if x.text == "length" {
				t.kind = "number"
			}
			if k := x.args[0].valueType.kind; k != "" && k != "string" {
				t.kind = "invalid"
			}
		case "abs", "floor", "ceil":
			t = scalarType{kind: "number", nullable: x.args[0].valueType.nullable}
			if k := x.args[0].valueType.kind; k != "" && k != "number" {
				t.kind = "invalid"
			}
		case "concat":
			t = scalarType{kind: "string"}
			for _, a := range x.args {
				if language == "spl" {
					t.nullable = t.nullable || a.valueType.nullable
				}
			}
		}
	}
	x.valueType = t
	return t
}
