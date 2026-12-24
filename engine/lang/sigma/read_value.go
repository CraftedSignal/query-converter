package sigma

import (
	"encoding/base64"
	"net"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// What names of kept values.
const (
	whatNested      = "nested-value"
	whatRegexFile   = "regex-file"
	whatNoSearch    = "empty-selection"
	whatModifier    = "modifier:"
	whatPlaceholder = "placeholder"
	whatEmptyList   = "empty-list"
	whatValue       = "value"
)

type valueKind int

const (
	kindString valueKind = iota
	kindRegex
	kindCIDR
	kindCompare
	kindExists
	kindFieldRef
)

var modifierAliases = map[string]string{"wide": "utf16le", "ignorecase": "i", "multiline": "m", "dotall": "s"}

var compareModifiers = map[string]plan.CmpOp{"lt": plan.Lt, "lte": plan.Le, "gt": plan.Gt, "gte": plan.Ge}

// Modifiers of the specification for which the model has no node.
var datePartModifiers = map[string]bool{"minute": true, "hour": true, "day": true, "week": true, "month": true, "year": true}

var placeholder = regexp.MustCompile(`%[^%\s]+%`)

// fieldSpec is a detection key "field|modifier|..." with its chain read. The
// zero value is a keyword search.
type fieldSpec struct {
	field            string
	kind             valueKind
	compare          plan.CmpOp
	steps            []string // string transformations and position modifiers, in order
	positioned       bool
	all, neq, expand bool
	anyOf            bool // the "any" word some rules write for the default
	cased            bool
	casedAfter       int // number of steps before the last "cased"
	ignoreCase       bool
	multiline        bool
	dotAll           bool
}

// parseField reads the modifier chain. bad is the first modifier that cannot
// be applied, with the reason.
func parseField(key string) (spec fieldSpec, reason plan.Reason, bad string) {
	parts := strings.Split(key, "|")
	spec.field = parts[0]
	for index, raw := range parts[1:] {
		m := strings.ToLower(raw)
		if alias, ok := modifierAliases[m]; ok {
			m = alias
		}
		ok := true
		switch m {
		case "re", "cidr":
			ok = index == 0
			spec.kind = kindRegex
			if m == "cidr" {
				spec.kind = kindCIDR
			}
		case "i", "m", "s":
			ok = spec.kind == kindRegex
			spec.ignoreCase = spec.ignoreCase || m == "i"
			spec.multiline = spec.multiline || m == "m"
			spec.dotAll = spec.dotAll || m == "s"
		case "lt", "lte", "gt", "gte":
			ok = spec.compare == "" && len(spec.steps) == 0 && !spec.cased && (spec.kind == kindString || spec.kind == kindFieldRef)
			spec.compare = compareModifiers[m]
			if spec.kind == kindString {
				spec.kind = kindCompare
			}
		case "exists":
			ok = index == 0
			spec.kind = kindExists
		case "fieldref":
			ok = !spec.positioned && len(spec.steps) == 0 && (spec.kind == kindString || spec.kind == kindCompare)
			spec.kind = kindFieldRef
			spec.cased = false
		case "contains", "startswith", "endswith":
			ok = spec.kind == kindString || spec.kind == kindFieldRef && spec.compare == ""
			spec.positioned = true
			spec.steps = append(spec.steps, m)
		case "windash", "base64", "base64offset", "utf16le", "utf16be", "utf16":
			ok = spec.kind == kindString
			spec.steps = append(spec.steps, m)
			if m != "windash" {
				spec.cased = false
			}
		case "cased":
			ok = spec.kind == kindString || spec.kind == kindFieldRef && spec.compare == ""
			spec.cased = true
			spec.casedAfter = len(spec.steps)
		case "all":
			ok = !spec.anyOf
			spec.all = true
		case "any":
			ok = !spec.all
			spec.anyOf = true
		case "neq":
			spec.neq = true
		case "expand":
			ok = spec.kind == kindString || spec.kind == kindRegex
			spec.expand = true
		default:
			if datePartModifiers[m] {
				return spec, plan.NotMapped, m
			}
			ok = false
		}
		// A keyword has no field: only these say something about it.
		if spec.field == "" {
			switch m {
			case "all", "any", "re", "i", "m", "s", "contains", "cased":
			default:
				ok = false
			}
		}
		if !ok {
			return spec, plan.Unreadable, m
		}
	}
	if spec.expand {
		for _, step := range spec.steps {
			if step != "contains" && step != "startswith" && step != "endswith" {
				return spec, plan.Unreadable, "expand"
			}
		}
	}
	return spec, "", ""
}

// field reads one "key: value" entry of a selection.
func (d *detector) field(e entry) plan.Truth {
	if e.key.ShortTag() == "!!merge" {
		return d.kept(e.span, plan.Unreadable, "merge-key")
	}
	spec, reason, bad := parseField(e.name)
	if bad != "" {
		return d.kept(e.span, reason, whatModifier+bad)
	}
	if spec.anyOf {
		d.assume(e.span, "`any` is not a Sigma modifier; it is read as: any of the values.")
	}
	n := resolve(e.value)
	if regexFile(n) {
		return d.kept(e.span, plan.External, whatRegexFile)
	}
	value := plan.Span{Start: d.offset(e.value), End: e.span.End}
	if value.Start > value.End {
		// A value that is not written, or an alias to one elsewhere.
		value = e.span
	}
	nodes, spans := []*yaml.Node{n}, []plan.Span{value}
	if n.Kind == yaml.SequenceNode {
		if len(n.Content) == 0 {
			return d.kept(e.span, plan.Unreadable, whatEmptyList)
		}
		nodes, spans = n.Content, d.items(n, e.span)
	}
	return d.values(spec, nodes, spans, e.span)
}

// regexFile says whether a value names a file of regular expressions, which
// Hayabusa rules write as "regexes:" or "allowlist:" under a field.
func regexFile(n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode || len(n.Content) != 2 || resolve(n.Content[1]).Kind != yaml.ScalarNode {
		return false
	}
	key := n.Content[0].Value
	return key == "regexes" || key == "allowlist"
}

// keptValue is why a value cannot be read.
type keptValue struct {
	reason plan.Reason
	what   string
}

func unreadable(what string) *keptValue { return &keptValue{plan.Unreadable, what} }

// values joins the tests of the values of one entry: any of them, or every one
// with the all modifier. span is the whole entry; it is what stays text when a
// value cannot be read.
func (d *detector) values(spec fieldSpec, nodes []*yaml.Node, spans []plan.Span, span plan.Span) plan.Truth {
	var groups []plan.Truth
	var leaves []plan.Expr
	seen := map[string]bool{}
	for i, n := range nodes {
		n = resolve(n)
		if n.Kind != yaml.ScalarNode {
			return d.kept(span, plan.Unreadable, whatNested)
		}
		n = d.loaded(spec, n, spans[i])
		if spec.expand && placeholder.MatchString(n.Value) {
			return d.kept(span, plan.External, whatPlaceholder)
		}
		tests, bad := spec.tests(n, spans[i])
		if bad != nil {
			return d.kept(span, bad.reason, bad.what)
		}
		group := make([]plan.Truth, len(tests))
		for j, test := range tests {
			group[j] = plan.Known(test)
			if key := plan.DumpExpr(test); !seen[key] {
				seen[key] = true
				leaves = append(leaves, test)
			}
		}
		groups = append(groups, plan.TOr(group...))
	}
	var out plan.Truth
	switch {
	case spec.all:
		out = plan.TAnd(groups...)
	default:
		if in := asIn(leaves); in != nil {
			out = plan.Known(in)
			break
		}
		items := make([]plan.Truth, len(leaves))
		for i, leaf := range leaves {
			items[i] = plan.Known(leaf)
		}
		out = plan.TOr(items...)
	}
	if spec.neq {
		return plan.TNot(out)
	}
	return out
}

// asIn returns the membership test for two or more equalities of one field, or
// nil.
func asIn(tests []plan.Expr) plan.Expr {
	if len(tests) < 2 {
		return nil
	}
	in := &plan.In{}
	for _, test := range tests {
		cmp, ok := test.(*plan.Cmp)
		if !ok || cmp.Op != plan.Eq {
			return nil
		}
		lit, ok := cmp.R.(*plan.Lit)
		if !ok {
			return nil
		}
		in.X = cmp.L
		in.CI = in.CI || cmp.CI
		in.Items = append(in.Items, lit)
	}
	return in
}

// tests returns the tests of one value, any of which makes it match.
func (spec fieldSpec) tests(n *yaml.Node, span plan.Span) ([]plan.Expr, *keptValue) {
	tag := n.ShortTag()
	subject := plan.Expr(&plan.Field{Name: spec.field})
	if spec.field == "" {
		subject = &plan.AnyField{}
	}
	one := func(e plan.Expr) ([]plan.Expr, *keptValue) { return []plan.Expr{e}, nil }
	ci := !spec.cased
	if tag == "!!null" {
		if spec.kind != kindString || len(spec.steps) > 0 || spec.cased || spec.expand || spec.field == "" {
			return nil, unreadable("null-value")
		}
		return one(&plan.IsNull{Span: span, X: subject})
	}
	switch spec.kind {
	case kindExists:
		var exists bool
		if tag != "!!bool" || n.Decode(&exists) != nil {
			return nil, unreadable(whatModifier + "exists")
		}
		null := &plan.IsNull{Span: span, X: subject}
		if exists {
			return one(&plan.Not{Span: span, X: null})
		}
		return one(null)
	case kindCompare:
		number, ok := numberLit(n, span)
		if !ok {
			return nil, unreadable("comparison-value")
		}
		return one(&plan.Cmp{Span: span, Op: spec.compare, L: subject, R: number})
	case kindCIDR:
		network, ok := cidr(n.Value)
		if !ok {
			return nil, unreadable(whatModifier + "cidr")
		}
		return one(&plan.Match{Span: span, Kind: plan.CIDR, X: subject, Pattern: &plan.Lit{Span: span, Kind: plan.String, Text: network}})
	case kindRegex:
		if tag != "!!str" {
			return nil, unreadable(whatModifier + "re")
		}
		if spec.dotAll && !spec.multiline && !spec.ignoreCase {
			if test, ok := lengthTest(n.Value, subject, span); ok {
				return one(test)
			}
		}
		flags := ""
		if spec.multiline {
			flags += "m"
		}
		if spec.dotAll {
			flags += "s"
		}
		pattern := n.Value
		if flags != "" {
			pattern = "(?" + flags + ")" + pattern
		}
		return one(&plan.Match{Span: span, Kind: plan.Regex, X: subject, Flavor: plan.Sigma, CI: spec.ignoreCase,
			Pattern: &plan.Lit{Span: span, Kind: plan.String, Text: pattern}})
	case kindFieldRef:
		name, ok := literalName(n.Value)
		if tag != "!!str" || !ok {
			return nil, unreadable(whatModifier + "fieldref")
		}
		other := &plan.Field{Span: span, Name: name}
		if spec.compare != "" {
			return one(&plan.Cmp{Span: span, Op: spec.compare, L: subject, R: other})
		}
		var open, close bool
		for _, step := range spec.steps {
			open = open || step != "startswith"
			close = close || step != "endswith"
		}
		kind := plan.Contains
		switch {
		case !open && !close:
			return one(&plan.Cmp{Span: span, Op: plan.Eq, L: subject, R: other, CI: ci})
		case !open:
			kind = plan.Prefix
		case !close:
			kind = plan.Suffix
		}
		return one(&plan.Match{Span: span, Kind: kind, X: subject, Pattern: other, CI: ci})
	}
	// Numbers and booleans that no modifier turns into text stay typed.
	if len(spec.steps) == 0 && spec.field != "" {
		switch tag {
		case "!!int", "!!float":
			number, ok := numberLit(n, span)
			if !ok {
				return nil, unreadable(whatValue)
			}
			return one(&plan.Cmp{Span: span, Op: plan.Eq, L: subject, R: number})
		case "!!bool":
			var b bool
			if n.Decode(&b) != nil {
				return nil, unreadable(whatValue)
			}
			return one(&plan.Cmp{Span: span, Op: plan.Eq, L: subject, R: &plan.Lit{Span: span, Kind: plan.Bool, Text: strconv.FormatBool(b)}})
		}
	}
	return spec.stringTests(n, subject, span)
}

var (
	decimalInt   = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	decimalFloat = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)
)

// numberLit keeps a decimal number as written and converts other YAML forms.
func numberLit(n *yaml.Node, span plan.Span) (*plan.Lit, bool) {
	tag := n.ShortTag()
	if tag != "!!int" && tag != "!!float" {
		return nil, false
	}
	lit := &plan.Lit{Span: span, Kind: plan.Int, Text: n.Value}
	if tag == "!!float" {
		lit.Kind = plan.Float
	}
	switch {
	case decimalInt.MatchString(n.Value):
		lit.Kind = plan.Int
		return lit, true
	case tag == "!!float" && decimalFloat.MatchString(n.Value):
		return lit, true
	case tag == "!!int":
		var v int64
		if n.Decode(&v) != nil {
			return nil, false
		}
		lit.Text = strconv.FormatInt(v, 10)
		return lit, true
	}
	return nil, false
}

// cidr returns the network as written, a bare address as a network of one.
func cidr(value string) (string, bool) {
	if _, _, err := net.ParseCIDR(value); err == nil {
		return value, true
	}
	ip := net.ParseIP(value)
	switch {
	case ip == nil:
		return "", false
	case strings.Contains(value, ":"):
		return value + "/128", true
	}
	return value + "/32", true
}

// literalName decodes a field name, which cannot hold wildcards.
func literalName(value string) (string, bool) {
	var b strings.Builder
	for _, t := range tokenize(value) {
		if t.wild != 0 {
			return "", false
		}
		b.WriteString(t.lit)
	}
	return b.String(), b.Len() > 0
}

// piece is a part of a Sigma string: literal text, "*", "?" or, with dash, any
// of the characters windash treats as equal.
type piece struct {
	lit  string
	wild byte
}

const dash = 'd'

var dashes = []string{"-", "/", "–", "—", "―"}

const (
	dashClass = `[-/–—―]`
	// Above this many spellings of one value, windash is written as a
	// character class instead of a list.
	maxDashVariants = 125
)

// tokenize splits a string into literals and wildcards. A backslash escapes
// "*", "?" and itself; before anything else it is a backslash.
func tokenize(value string) []piece {
	var out []piece
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, piece{lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '\\' && i+1 < len(value) && strings.IndexByte(`*?\`, value[i+1]) >= 0:
			i++
			lit.WriteByte(value[i])
		case c == '*' || c == '?':
			flush()
			out = append(out, piece{wild: c})
		default:
			lit.WriteByte(c)
		}
	}
	flush()
	return out
}

// open puts a "*" at the start or the end, unless there is one.
func open(s []piece, start, end bool) []piece {
	if start && (len(s) == 0 || s[0].wild != '*') {
		s = append([]piece{{wild: '*'}}, s...)
	}
	if end && (len(s) == 0 || s[len(s)-1].wild != '*') {
		s = append(s[:len(s):len(s)], piece{wild: '*'})
	}
	return s
}

// classify marks every dash character as interchangeable.
func classify(s []piece) []piece {
	var out []piece
	for _, p := range s {
		if p.wild != 0 {
			out = append(out, p)
			continue
		}
		start := 0
		for i, r := range p.lit {
			c := string(r)
			for _, d := range dashes {
				if c != d {
					continue
				}
				if i > start {
					out = append(out, piece{lit: p.lit[start:i]})
				}
				out = append(out, piece{wild: dash})
				start = i + len(c)
				break
			}
		}
		if start < len(p.lit) {
			out = append(out, piece{lit: p.lit[start:]})
		}
	}
	return out
}

// expand lists every spelling of the dash pieces. ok is false above the limit.
func expand(s []piece) ([][]piece, bool) {
	out := [][]piece{nil}
	for _, p := range s {
		if p.wild != dash {
			for i := range out {
				out[i] = appendPiece(out[i], p)
			}
			continue
		}
		if len(out)*len(dashes) > maxDashVariants {
			return nil, false
		}
		next := make([][]piece, 0, len(out)*len(dashes))
		for _, prefix := range out {
			for _, d := range dashes {
				next = append(next, appendPiece(prefix[:len(prefix):len(prefix)], piece{lit: d}))
			}
		}
		out = next
	}
	return out, true
}

// appendPiece appends p and joins adjacent literals. It never changes the
// elements s already has.
func appendPiece(s []piece, p piece) []piece {
	if n := len(s); n > 0 && p.wild == 0 && s[n-1].wild == 0 {
		return append(s[:n-1:n-1], piece{lit: s[n-1].lit + p.lit})
	}
	return append(s, p)
}

// variant is one spelling of a value after its modifiers.
type variant struct {
	pieces []piece
	ci     bool
}

// stringTests applies the modifier chain to a string value.
func (spec fieldSpec) stringTests(n *yaml.Node, subject plan.Expr, span plan.Span) ([]plan.Expr, *keptValue) {
	var start []piece
	if n.ShortTag() == "!!str" {
		start = tokenize(n.Value)
	} else if n.Value != "" {
		start = []piece{{lit: n.Value}}
	}
	variants := []variant{{pieces: start, ci: !spec.cased}}
	binary := ""
	for index, step := range spec.steps {
		var next []variant
		for _, v := range variants {
			switch step {
			case "contains":
				next = append(next, variant{open(v.pieces, true, true), v.ci})
			case "startswith":
				next = append(next, variant{open(v.pieces, false, true), v.ci})
			case "endswith":
				next = append(next, variant{open(v.pieces, true, false), v.ci})
			case "windash":
				marked := classify(v.pieces)
				for _, p := range marked {
					// An expansion compares without case unless "cased" follows it.
					if p.wild == dash && index >= spec.casedAfter {
						v.ci = true
					}
				}
				next = append(next, variant{marked, v.ci})
			default:
				spelled, ok := expand(v.pieces)
				if !ok {
					return nil, &keptValue{plan.NotMapped, whatModifier + "windash"}
				}
				for _, s := range spelled {
					encoded, ok := encode(step, s)
					if !ok {
						return nil, unreadable(whatModifier + step)
					}
					for _, e := range encoded {
						next = append(next, variant{e, v.ci})
					}
				}
			}
		}
		variants = next
		switch step {
		case "utf16le", "utf16be", "utf16":
			binary = step
		case "base64", "base64offset":
			binary = ""
		}
	}
	if binary != "" {
		// Bytes that no text comparison describes.
		return nil, &keptValue{plan.NotMapped, whatModifier + binary}
	}
	var out []plan.Expr
	for _, v := range variants {
		spelled, ok := expand(v.pieces)
		if !ok {
			out = append(out, dashRegex(v, subject, span))
			continue
		}
		for _, s := range spelled {
			out = append(out, patternTest(s, subject, v.ci, span))
		}
	}
	return out, nil
}

// encode applies base64 or UTF-16 to one spelling.
func encode(step string, s []piece) ([][]piece, bool) {
	if step == "base64" || step == "base64offset" {
		var value string
		switch {
		case len(s) == 1 && s[0].wild == 0:
			value = s[0].lit
		case len(s) != 0:
			return nil, false
		}
		if step == "base64" {
			return [][]piece{literal(base64.StdEncoding.EncodeToString([]byte(value)))}, true
		}
		var out [][]piece
		for offset, skip := range []int{0, 2, 3} {
			encoded := base64.StdEncoding.EncodeToString(append([]byte(strings.Repeat(" ", offset)), value...))
			end := len(encoded) - []int{0, 3, 2}[(len(value)+offset)%3]
			if skip >= end {
				// Nothing of the value is left to look for.
				return nil, false
			}
			out = append(out, literal(encoded[skip:end]))
		}
		return out, true
	}
	out := make([]piece, 0, len(s)+1)
	if step == "utf16" {
		out = append(out, piece{lit: "\xff\xfe"})
	}
	for _, p := range s {
		if p.wild == 0 {
			var b []byte
			for _, code := range utf16.Encode([]rune(p.lit)) {
				if step == "utf16be" {
					b = append(b, byte(code>>8), byte(code))
				} else {
					b = append(b, byte(code), byte(code>>8))
				}
			}
			p.lit = string(b)
		}
		out = appendPiece(out, p)
	}
	return [][]piece{out}, true
}

func literal(value string) []piece {
	if value == "" {
		return nil
	}
	return []piece{{lit: value}}
}

// patternTest turns a spelling into the plan's form for its wildcards.
func patternTest(s []piece, subject plan.Expr, ci bool, span plan.Span) plan.Expr {
	_, keyword := subject.(*plan.AnyField)
	if keyword {
		s = open(s, true, true)
	}
	var tokens []plan.GlobTok
	for _, p := range s {
		switch p.wild {
		case '*':
			if n := len(tokens); n > 0 && tokens[n-1].Any {
				continue
			}
			tokens = append(tokens, plan.GlobTok{Any: true})
		case '?':
			tokens = append(tokens, plan.GlobTok{One: true})
		default:
			tokens = append(tokens, plan.GlobTok{Lit: p.lit})
		}
	}
	if len(tokens) == 1 && tokens[0].Any {
		return &plan.Not{Span: span, X: &plan.IsNull{Span: span, X: subject}}
	}
	core := tokens
	leading := len(core) > 0 && core[0].Any
	if leading {
		core = core[1:]
	}
	trailing := len(core) > 0 && core[len(core)-1].Any
	if trailing {
		core = core[:len(core)-1]
	}
	if len(core) > 1 || len(core) == 1 && (core[0].Any || core[0].One) {
		return &plan.Match{Span: span, Kind: plan.Glob, X: subject, Glob: tokens, CI: ci}
	}
	text := &plan.Lit{Span: span, Kind: plan.String}
	if len(core) == 1 {
		text.Text = core[0].Lit
	}
	kind := plan.Contains
	switch {
	case !leading && !trailing:
		return &plan.Cmp{Span: span, Op: plan.Eq, L: subject, R: text, CI: ci}
	case !leading:
		kind = plan.Prefix
	case !trailing:
		kind = plan.Suffix
	}
	return &plan.Match{Span: span, Kind: kind, X: subject, Pattern: text, CI: ci}
}

// dashRegex writes a value with too many dash spellings as one regular
// expression with the same truth.
func dashRegex(v variant, subject plan.Expr, span plan.Span) plan.Expr {
	s := v.pieces
	_, keyword := subject.(*plan.AnyField)
	leading := keyword || len(s) > 0 && s[0].wild == '*'
	trailing := keyword || len(s) > 0 && s[len(s)-1].wild == '*'
	for len(s) > 0 && s[0].wild == '*' {
		s = s[1:]
	}
	for len(s) > 0 && s[len(s)-1].wild == '*' {
		s = s[:len(s)-1]
	}
	var b strings.Builder
	if !leading {
		b.WriteString("^")
	}
	wild := false
	for _, p := range s {
		switch p.wild {
		case '*':
			b.WriteString(".*")
			wild = true
		case '?':
			b.WriteString(".")
			wild = true
		case dash:
			b.WriteString(dashClass)
		default:
			b.WriteString(regexp.QuoteMeta(p.lit))
		}
	}
	if !trailing {
		b.WriteString("$")
	}
	pattern := b.String()
	if wild {
		pattern = "(?s)" + pattern
	}
	return &plan.Match{Span: span, Kind: plan.Regex, X: subject, Flavor: plan.Sigma, CI: v.ci,
		Pattern: &plan.Lit{Span: span, Kind: plan.String, Text: pattern}}
}
