package converter

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// A deliberately separate finite syntax reader. It consumes every stage and
// expression before evaluating rows, including dead input. It never uses the
// converter's parser, IR, emitter, scalar/type helpers or expected-value facts.
type snapshotRowToken struct{ kind, text string }
type snapshotRowExpr struct {
	op, text string
	args     []*snapshotRowExpr
}
type snapshotRowParser struct {
	tokens []snapshotRowToken
	at     int
}

func snapshotRowLex(text string) ([]snapshotRowToken, error) {
	out := []snapshotRowToken{}
	for i := 0; i < len(text); {
		c := text[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '"' || c == '\'' {
			quote := c
			i++
			var b strings.Builder
			closed := false
			for i < len(text) {
				c = text[i]
				i++
				if c == quote {
					closed = true
					break
				}
				if c == '\\' {
					if i == len(text) {
						return nil, fmt.Errorf("escape at EOF")
					}
					c = text[i]
					i++
					switch c {
					case '\\', '"', '\'', '|':
						b.WriteByte(c)
					case 'n':
						b.WriteByte('\n')
					case 'r':
						b.WriteByte('\r')
					case 't':
						b.WriteByte('\t')
					default:
						return nil, fmt.Errorf("unmodeled escape %q", c)
					}
				} else {
					b.WriteByte(c)
				}
			}
			if !closed {
				return nil, fmt.Errorf("unclosed quote")
			}
			kind := "string"
			if quote == '\'' {
				kind = "field"
			}
			out = append(out, snapshotRowToken{kind, b.String()})
			continue
		}
		if c >= '0' && c <= '9' {
			start := i
			for i < len(text) && ((text[i] >= '0' && text[i] <= '9') || strings.ContainsRune(".eE", rune(text[i]))) {
				i++
			}
			out = append(out, snapshotRowToken{"number", text[start:i]})
			continue
		}
		if unicode.IsLetter(rune(c)) || c == '_' {
			start := i
			for i < len(text) && ((text[i] >= 'a' && text[i] <= 'z') || (text[i] >= 'A' && text[i] <= 'Z') || (text[i] >= '0' && text[i] <= '9') || text[i] == '_') {
				i++
			}
			out = append(out, snapshotRowToken{"identifier", text[start:i]})
			continue
		}
		if strings.ContainsRune("()+-*,.[]=", rune(c)) {
			out = append(out, snapshotRowToken{string(c), string(c)})
			i++
			continue
		}
		return nil, fmt.Errorf("unknown scalar syntax %q", text[i:])
	}
	return out, nil
}
func (p *snapshotRowParser) take(k string) bool {
	if p.at < len(p.tokens) && p.tokens[p.at].kind == k {
		p.at++
		return true
	}
	return false
}
func (p *snapshotRowParser) expr(bp int) (*snapshotRowExpr, error) {
	if p.at == len(p.tokens) {
		return nil, fmt.Errorf("missing operand")
	}
	t := p.tokens[p.at]
	p.at++
	var x *snapshotRowExpr
	switch t.kind {
	case "number", "string", "field":
		x = &snapshotRowExpr{op: t.kind, text: t.text}
	case "identifier":
		x = &snapshotRowExpr{op: "field", text: t.text}
		if p.take("(") {
			x.op = "call"
			if !p.take(")") {
				for {
					a, e := p.expr(0)
					if e != nil {
						return nil, e
					}
					x.args = append(x.args, a)
					if p.take(")") {
						break
					}
					if !p.take(",") {
						return nil, fmt.Errorf("missing call comma")
					}
				}
			}
			switch x.text {
			case "json_object":
				if len(x.args)%2 != 0 {
					return nil, fmt.Errorf("odd JSON members")
				}
			case "json_array":
				if len(x.args) < 2 {
					return nil, fmt.Errorf("array tuple arity")
				}
				for _, a := range x.args {
					if snapshotRowHasJSON(a) {
						return nil, fmt.Errorf("nested JSON tuple member profile")
					}
				}
			case "json_extract":
				if len(x.args) != 2 || x.args[1].op != "string" {
					return nil, fmt.Errorf("single literal array path required")
				}
				if _, e := snapshotRowArrayIndex(x.args[1].text); e != nil {
					return nil, e
				}
			case "json_extract_exact":
				if len(x.args) != 2 {
					return nil, fmt.Errorf("extract arity")
				}
			case "abs":
				if len(x.args) != 1 {
					return nil, fmt.Errorf("abs arity")
				}
			case "strcat":
				if len(x.args) == 0 {
					return nil, fmt.Errorf("strcat arity")
				}
			default:
				return nil, fmt.Errorf("unknown call %s", x.text)
			}
		}
	case "[":
		if p.at == len(p.tokens) || p.tokens[p.at].kind != "string" {
			return nil, fmt.Errorf("unknown flat field")
		}
		x = &snapshotRowExpr{op: "field", text: p.tokens[p.at].text}
		p.at++
		if !p.take("]") {
			return nil, fmt.Errorf("flat field close")
		}
	case "(":
		var e error
		x, e = p.expr(0)
		if e != nil {
			return nil, e
		}
		if !p.take(")") {
			return nil, fmt.Errorf("missing close")
		}
	case "+", "-":
		a, e := p.expr(30)
		if e != nil {
			return nil, e
		}
		x = &snapshotRowExpr{op: "unary", text: t.kind, args: []*snapshotRowExpr{a}}
	default:
		return nil, fmt.Errorf("unexpected token %+v", t)
	}
	for p.at < len(p.tokens) {
		t = p.tokens[p.at]
		prec := -1
		switch t.kind {
		case "+", "-", ".":
			prec = 10
		case "*":
			prec = 20
		}
		if prec < bp {
			break
		}
		p.at++
		y, e := p.expr(prec + 1)
		if e != nil {
			return nil, e
		}
		x = &snapshotRowExpr{op: "binary", text: t.kind, args: []*snapshotRowExpr{x, y}}
	}
	return x, nil
}
func snapshotRowExpression(text string) (*snapshotRowExpr, error) {
	ts, e := snapshotRowLex(text)
	if e != nil {
		return nil, e
	}
	p := snapshotRowParser{tokens: ts}
	x, e := p.expr(0)
	if e != nil {
		return nil, e
	}
	if p.at != len(ts) {
		return nil, fmt.Errorf("unconsumed expression %v", ts[p.at:])
	}
	if _, _, e := snapshotRowKnown(x); e != nil {
		return nil, e
	}
	return x, nil
}
func snapshotRowNumber(v any) (float64, error) {
	n, ok := v.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || math.Abs(n) > 9007199254740991 {
		return 0, fmt.Errorf("outside exact integer model: %v", v)
	}
	if n == 0 {
		return float64(0), nil
	}
	return n, nil
}

// A separate finite reader check, before rows: known invalid scalar children
// cannot hide in an unknown-field expression or an empty input bag.
func snapshotRowHasJSON(x *snapshotRowExpr) bool {
	if x.op == "call" && strings.HasPrefix(x.text, "json_") {
		return true
	}
	for _, a := range x.args {
		if snapshotRowHasJSON(a) {
			return true
		}
	}
	return false
}

type snapshotRowFact struct {
	value any
	known bool
	kind  string
}

func snapshotRowKnown(x *snapshotRowExpr) (any, bool, error) {
	fact, err := snapshotRowFacts(x)
	return fact.value, fact.known, err
}
func snapshotRowFacts(x *snapshotRowExpr) (snapshotRowFact, error) {
	if x.op == "field" {
		return snapshotRowFact{}, nil
	}
	facts := make([]snapshotRowFact, len(x.args))
	known := true
	for i, a := range x.args {
		fact, err := snapshotRowFacts(a)
		if err != nil {
			return snapshotRowFact{}, err
		}
		facts[i] = fact
		known = known && fact.known
	}
	// The direct pack's exact size does not depend on unknown member values.
	// This is local syntax shape, not an inferred source or stage-flow fact.
	if x.op == "call" && x.text == "json_extract" && len(x.args) == 2 && x.args[0].op == "call" && x.args[0].text == "json_array" {
		index, err := snapshotRowArrayIndex(x.args[1].text)
		if err != nil {
			return snapshotRowFact{}, err
		}
		if index >= len(x.args[0].args) {
			return snapshotRowFact{}, fmt.Errorf("known direct array index out of range")
		}
	}
	require := func(kind string, selected []snapshotRowFact) error {
		for _, fact := range selected {
			if fact.kind != "" && fact.kind != kind {
				return fmt.Errorf("known scalar operand type contradiction")
			}
		}
		return nil
	}
	kind := ""
	switch x.op {
	case "number":
		kind = "number"
	case "string":
		kind = "string"
	case "unary":
		kind = "number"
		if err := require(kind, facts); err != nil {
			return snapshotRowFact{}, err
		}
	case "binary":
		kind = "number"
		if x.text == "." {
			kind = "string"
		}
		if err := require(kind, facts); err != nil {
			return snapshotRowFact{}, err
		}
	case "call":
		switch x.text {
		case "abs":
			kind = "number"
			if err := require(kind, facts); err != nil {
				return snapshotRowFact{}, err
			}
		case "strcat":
			kind = "string"
			if err := require(kind, facts); err != nil {
				return snapshotRowFact{}, err
			}
		case "json_array", "json_object":
			kind = "string"
		case "json_extract", "json_extract_exact":
			if err := require("string", facts); err != nil {
				return snapshotRowFact{}, err
			}
		}
	}
	// A known result family survives unknown argument values. This does not
	// assert any type for an unknown source field; actual row values still pass
	// the independent finite evaluator's operand/range checks.
	fact := snapshotRowFact{known: known, kind: kind}
	if !known {
		return fact, nil
	}
	value, err := x.value(planRow{})
	if err != nil {
		return snapshotRowFact{}, err
	}
	fact.value = value
	if fact.kind == "" {
		switch value.(type) {
		case string:
			fact.kind = "string"
		case float64:
			fact.kind = "number"
		}
	}
	return fact, nil
}

var snapshotRowIndexPattern = regexp.MustCompile(`^\{(0|[1-9][0-9]*)\}$`)

func snapshotRowArrayIndex(path string) (int, error) {
	match := snapshotRowIndexPattern.FindStringSubmatch(path)
	if match == nil {
		return 0, fmt.Errorf("noncanonical array path")
	}
	return strconv.Atoi(match[1])
}
func snapshotRowJSONScalar(v any) (any, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return snapshotRowNumber(v)
}
func (x *snapshotRowExpr) value(row planRow) (any, error) {
	if x.op == "field" {
		return row[x.text], nil
	}
	if x.op == "string" {
		return x.text, nil
	}
	if x.op == "number" {
		n, e := strconv.ParseFloat(x.text, 64)
		if e != nil {
			return nil, e
		}
		return snapshotRowNumber(n)
	}
	a := []any{}
	for _, arg := range x.args {
		v, e := arg.value(row)
		if e != nil {
			return nil, e
		}
		a = append(a, v)
	}
	if x.op == "unary" {
		v, e := snapshotRowNumber(a[0])
		if e != nil {
			return nil, e
		}
		if x.text == "-" {
			v = -v
		}
		return snapshotRowNumber(v)
	}
	if x.op == "binary" {
		if x.text == "." {
			l, lok := a[0].(string)
			r, rok := a[1].(string)
			if !lok || !rok {
				return nil, fmt.Errorf("concat type")
			}
			return l + r, nil
		}
		l, e := snapshotRowNumber(a[0])
		if e != nil {
			return nil, e
		}
		r, e := snapshotRowNumber(a[1])
		if e != nil {
			return nil, e
		}
		switch x.text {
		case "+":
			return snapshotRowNumber(l + r)
		case "-":
			return snapshotRowNumber(l - r)
		case "*":
			return snapshotRowNumber(l * r)
		}
	}
	if x.op == "call" {
		switch x.text {
		case "json_array":
			for _, v := range a {
				if _, e := snapshotRowJSONScalar(v); e != nil {
					return nil, e
				}
			}
			encoded, e := json.Marshal(a)
			return string(encoded), e
		case "json_extract":
			text, ok := a[0].(string)
			if !ok {
				return nil, fmt.Errorf("non-string JSON holder")
			}
			path, ok := a[1].(string)
			if !ok {
				return nil, fmt.Errorf("nonliteral array path")
			}
			index, e := snapshotRowArrayIndex(path)
			if e != nil {
				return nil, e
			}
			var array []any
			if e := json.Unmarshal([]byte(text), &array); e != nil {
				return nil, e
			}
			if index >= len(array) {
				return nil, fmt.Errorf("missing array member")
			}
			return snapshotRowJSONScalar(array[index])
		case "json_object":
			object := map[string]any{}
			for i := 0; i < len(a); i += 2 {
				key, ok := a[i].(string)
				if !ok {
					return nil, fmt.Errorf("JSON key type")
				}
				if _, ok := object[key]; ok {
					return nil, fmt.Errorf("duplicate JSON key")
				}
				object[key] = a[i+1]
			}
			encoded, e := json.Marshal(object)
			return string(encoded), e
		case "json_extract_exact":
			text, ok := a[0].(string)
			if !ok {
				return nil, fmt.Errorf("non-string JSON holder")
			}
			key, ok := a[1].(string)
			if !ok {
				return nil, fmt.Errorf("non-string JSON key")
			}
			var object map[string]any
			if e := json.Unmarshal([]byte(text), &object); e != nil {
				return nil, e
			}
			return object[key], nil
		case "abs":
			n, e := snapshotRowNumber(a[0])
			if e != nil {
				return nil, e
			}
			return math.Abs(n), nil
		case "strcat":
			var b strings.Builder
			for _, v := range a {
				s, ok := v.(string)
				if !ok {
					return nil, fmt.Errorf("strcat coercion")
				}
				b.WriteString(s)
			}
			return b.String(), nil
		}
	}
	return nil, fmt.Errorf("unknown AST")
}

type snapshotRowBinding struct {
	field string
	value *snapshotRowExpr
}
type snapshotRowStage struct {
	command  string
	bindings []snapshotRowBinding
	fields   []string
	count    int
}

func snapshotRowFields(text string, comma bool) ([]string, error) {
	ts, e := snapshotRowLex(text)
	if e != nil {
		return nil, e
	}
	p := snapshotRowParser{tokens: ts}
	fields := []string{}
	for p.at < len(ts) {
		x, e := p.expr(40)
		if e != nil || x.op != "field" {
			return nil, fmt.Errorf("unknown output field %s", text)
		}
		fields = append(fields, x.text)
		if p.at == len(ts) {
			break
		}
		if comma && !p.take(",") {
			return nil, fmt.Errorf("field comma")
		}
	}
	return fields, nil
}
func snapshotSyntaxRows(t *testing.T, language, text string, initial []planRow) []planRow {
	t.Helper()
	parts := splStringSyntaxParts(t, text, '|')
	source := strings.TrimSpace(parts[0])
	if language == "spl" {
		source = strings.TrimPrefix(strings.TrimPrefix(source, "search "), "index=")
	}
	if source == "" || strings.ContainsAny(source, " =()[]") {
		t.Fatalf("unknown finite source %q", parts[0])
	}
	stages := []snapshotRowStage{}
	for _, part := range parts[1:] {
		cmd, args, _ := strings.Cut(strings.TrimSpace(part), " ")
		stage := snapshotRowStage{command: cmd}
		switch cmd {
		case "eval", "extend":
			for _, binding := range splStringSyntaxParts(t, args, ',') {
				pieces := splStringSyntaxParts(t, binding, '=')
				if len(pieces) != 2 {
					t.Fatalf("unmodeled assignment %q", binding)
				}
				fs, e := snapshotRowFields(pieces[0], false)
				if e != nil || len(fs) != 1 {
					t.Fatalf("assignment field: %v", e)
				}
				x, e := snapshotRowExpression(pieces[1])
				if e != nil {
					t.Fatalf("scalar %q: %v", pieces[1], e)
				}
				stage.bindings = append(stage.bindings, snapshotRowBinding{fs[0], x})
			}
		case "table", "project", "project-away", "fields":
			if cmd == "fields" {
				if !strings.HasPrefix(args, "- ") {
					t.Fatal("inclusive fields unsupported in model")
				}
				args = strings.TrimSpace(args[1:])
			}
			fs, e := snapshotRowFields(args, language == "kql")
			if e != nil {
				t.Fatal(e)
			}
			stage.fields = fs
		case "take", "head":
			n, e := strconv.Atoi(strings.TrimSpace(args))
			if e != nil || n < 0 {
				t.Fatal("unknown row cut")
			}
			stage.count = n
		default:
			t.Fatalf("unmodeled complete pipeline stage %q", part)
		}
		stages = append(stages, stage)
	}
	rows := []planRow{}
	for _, r := range initial {
		rows = append(rows, clonePlanRow(r))
	}
	for _, s := range stages {
		switch s.command {
		case "eval", "extend":
			for _, r := range rows {
				input := clonePlanRow(r)
				for _, b := range s.bindings {
					read := r
					if s.command == "extend" {
						read = input
					}
					value, e := b.value.value(read)
					if e != nil {
						t.Fatal(e)
					}
					if value == nil && language == "spl" {
						delete(r, b.field)
					} else {
						r[b.field] = value
					}
				}
			}
		case "table", "project":
			for i, r := range rows {
				out := planRow{}
				for _, f := range s.fields {
					if v, ok := r[f]; ok {
						out[f] = v
					}
				}
				rows[i] = out
			}
		case "project-away", "fields":
			for _, r := range rows {
				for _, f := range s.fields {
					delete(r, f)
				}
			}
		case "take", "head":
			if s.count < len(rows) {
				rows = rows[:s.count]
			}
		}
	}
	return rows
}
func TestSnapshotSyntaxOracleMutations(t *testing.T) {
	initial := []planRow{{"id": float64(17)}}
	good := `index=alpha | eval a=5,b=-2 | eval a=json_object("0",a+b,"1",a+1) | eval b=json_extract_exact(a,"1") | eval a=json_extract_exact(a,"0") | table a b id`
	want := []planRow{{"a": float64(3), "b": float64(6), "id": float64(17)}}
	assertPlanRows(t, snapshotSyntaxRows(t, "spl", good, initial), want)
	sequential := `index=alpha | eval a=5,b=-2 | eval a=a+b,b=a+1 | table a b id`
	if reflect.DeepEqual(snapshotSyntaxRows(t, "spl", sequential, initial), want) {
		t.Fatal("reader missed sequential snapshot mutation")
	}
	bad, parseErr := snapshotRowExpression(`json_extract_exact("not json","0")`)
	if parseErr == nil {
		if _, err := bad.value(planRow{}); err == nil {
			t.Fatal("reader accepted early restored holder")
		}
	}
	for _, text := range []string{`opaque(1)`, `1 / 2`, `json_object("0",1) trailing`, `json_extract_exact(a)`} {
		if _, err := snapshotRowExpression(text); err == nil {
			t.Fatalf("reader accepted unknown expression %s", text)
		}
	}
}

// Branch/common/join proof reader: ordered source bags, one-to-many joins and
// all nested syntax are consumed directly. The finite scalar reader above
// remains the only scalar evaluator; no production reconstruction is called.
func snapshotSyntaxBag(t *testing.T, language, text string, data map[string][]planRow) []planRow {
	t.Helper()
	parts := splStringSyntaxParts(t, text, '|')
	source := strings.TrimSpace(parts[0])
	rows := []planRow{}
	if language == "kql" && strings.HasPrefix(source, "union ") {
		for _, raw := range splStringSyntaxParts(t, strings.TrimPrefix(source, "union "), ',') {
			raw = strings.TrimSpace(raw)
			if !strings.HasPrefix(raw, "(") || !strings.HasSuffix(raw, ")") {
				t.Fatal("unmodeled initial union")
			}
			rows = append(rows, snapshotSyntaxBag(t, language, raw[1:len(raw)-1], data)...)
		}
	} else {
		name := source
		if language == "spl" {
			name = strings.TrimPrefix(strings.TrimPrefix(name, "search "), "index=")
		}
		if name == "" || strings.ContainsAny(name, " ()[]=") {
			t.Fatalf("unknown finite source %q", source)
		}
		for _, r := range data[name] {
			rows = append(rows, clonePlanRow(r))
		}
	}
	for _, part := range parts[1:] {
		cmd, args, _ := strings.Cut(strings.TrimSpace(part), " ")
		switch cmd {
		case "union", "append":
			separator := byte(',')
			if language == "spl" {
				separator = ','
			}
			branches := splStringSyntaxParts(t, args, separator)
			for _, raw := range branches {
				raw = strings.TrimSpace(raw)
				open, close := "(", ")"
				if language == "spl" {
					open, close = "[", "]"
				}
				if !strings.HasPrefix(raw, open) || !strings.HasSuffix(raw, close) {
					t.Fatalf("unmodeled branch %q", raw)
				}
				rows = append(rows, snapshotSyntaxBag(t, language, raw[1:len(raw)-1], data)...)
			}
		case "sort":
			type key struct {
				field       string
				desc, first bool
			}
			keys := []key{}
			if language == "spl" {
				if !strings.HasPrefix(args, "0 ") {
					t.Fatal("capped sorting in fixture")
				}
				args = strings.TrimSpace(args[2:])
			} else {
				if !strings.HasPrefix(args, "by ") {
					t.Fatal("sort by missing")
				}
				args = strings.TrimSpace(args[3:])
			}
			for _, raw := range splStringSyntaxParts(t, args, ',') {
				words := strings.Fields(raw)
				k := key{}
				if language == "spl" {
					if len(words) != 1 || len(words[0]) < 2 || (words[0][0] != '+' && words[0][0] != '-') {
						t.Fatalf("unknown finite SPL sort %q", raw)
					}
					k.field, k.desc = words[0][1:], words[0][0] == '-'
				} else {
					if (len(words) != 2 && len(words) != 4) || (words[1] != "asc" && words[1] != "desc") {
						t.Fatalf("unknown finite KQL sort %q", raw)
					}
					k.field, k.desc = words[0], words[1] == "desc"
					k.first = !k.desc
					if len(words) == 4 {
						if words[2] != "nulls" || (words[3] != "last" && words[3] != "first") {
							t.Fatal("null order")
						}
						k.first = words[3] == "first"
					}
				}
				if strings.ContainsAny(k.field, " ,()[]") {
					t.Fatal("unknown sort field")
				}
				keys = append(keys, k)
			}
			sort.SliceStable(rows, func(i, j int) bool {
				for _, k := range keys {
					a, b := rows[i][k.field], rows[j][k.field]
					cmp := 0
					if a == nil || b == nil {
						if a != b {
							cmp = 1
							if a == nil {
								cmp = -1
							}
							if !k.first {
								cmp = -cmp
							}
						}
					} else {
						x, xe := snapshotRowNumber(a)
						y, ye := snapshotRowNumber(b)
						if xe != nil || ye != nil {
							t.Fatal("sort model expects nullable integers")
						}
						if x < y {
							cmp = -1
						} else if x > y {
							cmp = 1
						}
						if k.desc {
							cmp = -cmp
						}
					}
					if cmp != 0 {
						return cmp < 0
					}
				}
				return false
			})
		case "reverse":
			if strings.TrimSpace(args) != "" {
				t.Fatal("reverse args")
			}
			for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
				rows[i], rows[j] = rows[j], rows[i]
			}
		case "where":
			p := membershipRowReader{t: t, tokens: splStringTruthTokens(t, args)}
			f := p.or()
			if p.at != len(p.tokens) {
				t.Fatalf("unconsumed predicate %v", p.tokens[p.at:])
			}
			kept := []planRow{}
			for _, r := range rows {
				if f(r) == 1 {
					kept = append(kept, r)
				}
			}
			rows = kept
		case "join":
			marker := " ["
			if language == "kql" {
				marker = " ("
			}
			head, tail, ok := strings.Cut(args, marker)
			if !ok {
				t.Fatalf("join region %q", args)
			}
			kind, key := "", ""
			rhs := ""
			if language == "spl" {
				if !strings.HasSuffix(tail, "]") {
					t.Fatal("join closing bracket")
				}
				rhs = tail[:len(tail)-1]
				words := strings.Fields(head)
				if len(words) != 3 || words[1] != "max=0" || !strings.HasPrefix(words[0], "type=") {
					t.Fatalf("join native profile %q", head)
				}
				kind = strings.TrimPrefix(words[0], "type=")
				fields, err := snapshotRowFields(words[2], false)
				if err != nil || len(fields) != 1 {
					t.Fatal("unknown native join field")
				}
				key = fields[0]
			} else {
				rhs, key, ok = strings.Cut(tail, ") on ")
				if !ok {
					t.Fatal("join on clause")
				}
				kind = strings.TrimPrefix(head, "kind=")
			}
			if kind != "inner" && kind != "left" && kind != "leftouter" {
				t.Fatal("join kind")
			}
			right := snapshotSyntaxBag(t, language, rhs, data)
			joined := []planRow{}
			for _, l := range rows {
				matches := 0
				for _, r := range right {
					if l[key] == nil || r[key] == nil || !reflect.DeepEqual(l[key], r[key]) {
						continue
					}
					matches++
					out := clonePlanRow(l)
					for k, v := range r {
						if k == key {
							if language == "kql" {
								out[k+"1"] = v
							}
						} else {
							out[k] = v
						}
					}
					joined = append(joined, out)
				}
				if matches == 0 && kind != "inner" {
					joined = append(joined, clonePlanRow(l))
				}
			}
			rows = joined
		default:
			rows = snapshotSyntaxRows(t, language, "fixture | "+part, rows)
		}
	}
	return rows
}
