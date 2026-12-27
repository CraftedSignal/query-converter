package spl

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// The ISO 8601 spellings a time held as text is read with.
var isoFormats = []string{"%Y-%m-%dT%H:%M:%S.%N%Z", "%Y-%m-%dT%H:%M:%S%Z"}

// literalTime recognizes a Kusto conversion of written text. Resolve it before
// placing a filter as well as when writing a value: a known event-time bound
// belongs in earliest/latest on the first rendering, not only on a read-back.
func literalTime(e plan.Expr) (*plan.Lit, bool) {
	c, ok := e.(*plan.Call)
	if !ok || c.Fn != plan.FnToTime || c.Lang != plan.KQL || len(c.Args) != 1 {
		return nil, false
	}
	lit, ok := c.Args[0].(*plan.Lit)
	if !ok || lit.Kind != plan.String {
		return nil, false
	}
	if _, known := readInstant(lit.Text); !known {
		return nil, false
	}
	return &plan.Lit{Span: c.Span, Kind: plan.Time, Text: lit.Text}, true
}

// textTime writes the conversion of a value to a time.
func (p *printer) textTime(x plan.Expr) (piece, *emit.Cannot) {
	v, no := p.value(x)
	if no != nil {
		return v, no
	}
	var parts []string
	for _, format := range isoFormats {
		parts = append(parts, "strptime("+v.text+", "+quote(format)+")")
	}
	// A value that is a time already stays.
	return atomic("coalesce(" + strings.Join(append(parts, "tonumber("+v.text+")"), ", ") + ")"), nil
}

var backReference = regexp.MustCompile(`\\[1-9]`)

// captured writes the text a group of an expression matches, and nothing
// when the expression does not match.
func (p *printer) captured(s plan.Expr, pattern string, group int) (piece, bool, *emit.Cannot) {
	whole := `^[\s\S]*?(?:` + pattern + `)[\s\S]*$`
	if group == 0 {
		if backReference.MatchString(pattern) {
			return piece{}, false, nil
		}
		whole, group = `^[\s\S]*?(`+pattern+`)[\s\S]*$`, 1
	}
	v, no := p.value(s)
	if no != nil {
		return v, true, no
	}
	return atomic("if(match(" + v.text + ", " + quote(pattern) + "), replace(" + v.text + ", " + quote(whole) + ", " +
		quote(`\`+strconv.Itoa(group)) + "), null())"), true, nil
}

const urlScheme = `^[A-Za-z][A-Za-z0-9+.\-]*://`

// urlParts match, in the first group, a member of an address written as
// scheme://user:password@host:port/path?query#fragment.
var urlParts = map[string]string{
	"Scheme":   `^([A-Za-z][A-Za-z0-9+.\-]*)://`,
	"Host":     urlScheme + `(?:[^/?#@]*@)?(\[[^\]]*\]|[^/?#:]*)`,
	"Port":     urlScheme + `(?:[^/?#@]*@)?(?:\[[^\]]*\]|[^/?#:]*):([0-9]+)`,
	"Path":     urlScheme + `[^/?#]*([^?#]*)`,
	"Fragment": urlScheme + `[^#]*#([\s\S]*)`,
	"Username": urlScheme + `([^/?#@:]*)(?::[^/?#@]*)?@`,
	"Password": urlScheme + `[^/?#@:]*:([^/?#@]*)@`,
}

// pathMembers are the members of parse_path.
var pathMembers = []string{"Scheme", "RootPath", "DirectoryPath", "DirectoryName", "Filename", "Extension", "AlternateDataStreamName"}

// noMember writes a member that the result of a function never has.
func (p *printer) noMember(span plan.Span, function, member string) piece {
	p.note(span, "function-nuance", function+" has no member "+member+", so it gives nothing here as in the source.")
	return atomic("null()")
}

// urlMember writes one member of parse_url.
func (p *printer) urlMember(x *plan.Index) (piece, bool, *emit.Cannot) {
	c, ok := x.X.(*plan.Call)
	key, lit := x.Key.(*plan.Lit)
	if !ok || !lit || !urlCall(c) || key.Text == "Query Parameters" {
		return piece{}, false, nil
	}
	if urlParts[key.Text] == "" {
		return p.noMember(x.Span, "parse_url", key.Text), true, nil
	}
	p.note(x.Span, "function-nuance", "The "+key.Text+" is read from an address written with a scheme (scheme://host/path); one without gives nothing.")
	pattern := urlParts[key.Text]
	v, no := p.value(c.Args[0])
	return atomic("if(match(" + v.text + ", " + quote(pattern) + "), replace(" + v.text + ", " + quote(pattern+`[\s\S]*$`) + ", " + quote(`\1`) + "), null())"), true, no
}

// urlCall reports parse_url under either of its names.
func urlCall(c *plan.Call) bool { return kqlNamed(c, "parse_url", 1) || kqlNamed(c, "parseurl", 1) }

func kqlNamed(c *plan.Call, name string, args int) bool {
	return c.Fn == "" && c.Lang == plan.KQL && strings.EqualFold(c.Native, name) && len(c.Args) == args
}

const geoFunction = "geo_info_from_ip_address"

// geoMembers pairs the members of the KQL function with the fields iplocation
// adds, in the order the reader lists them.
var geoMembers = []struct{ member, field string }{
	{"city", "City"}, {"country", "Country"}, {"state", "Region"}, {"latitude", "lat"}, {"longitude", "lon"},
}

func geoCall(e plan.Expr) (plan.Expr, bool) {
	c, ok := e.(*plan.Call)
	if !ok || !kqlNamed(c, geoFunction, 1) {
		return nil, false
	}
	return c.Args[0], true
}

func geoRead(e plan.Expr) (address plan.Expr, field string, ok bool) {
	x, ok := e.(*plan.Index)
	if !ok {
		return nil, "", false
	}
	key, lit := x.Key.(*plan.Lit)
	address, ok = geoCall(x.X)
	if !ok || !lit {
		return nil, "", false
	}
	for _, m := range geoMembers {
		if m.member == key.Text {
			return address, m.field, true
		}
	}
	return nil, "", false
}

// located reports the step that is iplocation written as a step: it names
// every field the command adds, with one prefix.
func located(st plan.Stage) (prefix string, address plan.Expr, ok bool) {
	x, ok := st.(*plan.Extend)
	if !ok || len(x.Sets) != len(geoMembers) {
		return "", nil, false
	}
	for i, set := range x.Sets {
		from, field, read := geoRead(set.Value)
		if !read || field != geoMembers[i].field || !strings.HasSuffix(set.Name, field) {
			return "", nil, false
		}
		name := strings.TrimSuffix(set.Name, field)
		if i > 0 && (name != prefix || !sameExpr(from, address)) {
			return "", nil, false
		}
		prefix, address = name, from
	}
	return prefix, address, true
}

func sameExpr(a, b plan.Expr) bool {
	x, ok := a.(*plan.Field)
	y, also := b.(*plan.Field)
	return ok && also && x.Name == y.Name
}

// iplocation writes the command for one address.
func (p *printer) iplocation(prefix string, address plan.Expr) (string, *emit.Cannot) {
	name, ok := fieldName(address)
	if !ok {
		return "", emit.No(plan.NotMapped, "fn:"+geoFunction)
	}
	p.note(plan.Span{}, "function-nuance", "iplocation looks addresses up in another database than the source's function.")
	text := "iplocation "
	if prefix != "" {
		text += "prefix=" + word(prefix) + " "
	}
	return text + column(name), nil
}

// lookedUp writes, before a step that asks where an address is, the command
// that looks it up, and gives the step reading the command's fields.
func (p *printer) lookedUp(st plan.Stage) (plan.Stage, []string, []string, *emit.Cannot) {
	asked := false
	for _, e := range plan.StageExprs(st) {
		plan.Walk(e, func(n plan.Expr) {
			_, ok := geoCall(n)
			asked = asked || ok
		})
	}
	if !asked {
		return st, nil, nil, nil
	}
	var steps, globs []string
	var failed *emit.Cannot
	prefixes := map[string]string{}
	lookUp := func(address plan.Expr) (string, bool) {
		name, ok := fieldName(address)
		if !ok {
			failed = emit.No(plan.NotMapped, "fn:"+geoFunction)
			return "", false
		}
		if prefix, done := prefixes[name]; done {
			return prefix, true
		}
		prefix := p.unused(name+"_geo") + "_"
		step, no := p.iplocation(prefix, address)
		if no != nil {
			failed = no
			return "", false
		}
		steps = append(steps, step)
		globs = append(globs, column(prefix+"*"))
		prefixes[name] = prefix
		return prefix, true
	}
	// Members first: a whole answer is only needed where none is picked.
	member := func(e plan.Expr) plan.Expr {
		address, field, ok := geoRead(e)
		if !ok {
			return e
		}
		prefix, ok := lookUp(address)
		if !ok {
			return e
		}
		return &plan.Field{Span: e.Pos(), Name: prefix + field}
	}
	whole := func(e plan.Expr) plan.Expr {
		address, ok := geoCall(e)
		if !ok {
			return e
		}
		prefix, ok := lookUp(address)
		if !ok {
			return e
		}
		c := &plan.Call{Span: e.Pos(), Fn: plan.FnBag, Native: "bag_pack"}
		for _, m := range geoMembers {
			c.Args = append(c.Args, plan.Str(m.member), &plan.Field{Span: e.Pos(), Name: prefix + m.field})
		}
		return c
	}
	out := plan.MapStage(plan.MapStage(st, member), whole)
	return out, steps, globs, failed
}

// object writes an object literal.
func (p *printer) object(c *plan.Call) (piece, bool, *emit.Cannot) {
	// With no members it is the empty object, as the JSON functions page
	// writes it: eval my_object=json_object().
	if len(c.Args)%2 != 0 {
		return piece{}, false, nil
	}
	args := make([]string, len(c.Args))
	for i, arg := range c.Args {
		v, no := p.jsonValue(arg)
		if no != nil {
			return piece{}, true, no
		}
		args[i] = v.text
	}
	return atomic("json_object(" + strings.Join(args, ", ") + ")"), true, nil
}

// constantSpans adds up timespans written as a calculation, as in ago(2 * 5m).
func constantSpans(e plan.Expr) plan.Expr {
	a, ok := e.(*plan.Arith)
	if !ok {
		return e
	}
	count := func(x plan.Expr) (int, bool) {
		n, ok := intValue(x)
		return n, ok && n >= 0
	}
	l, leftSpan := seconds(a.L)
	r, rightSpan := seconds(a.R)
	total := 0
	switch {
	case leftSpan && rightSpan && a.Op == "+":
		total = l + r
	case leftSpan && rightSpan && a.Op == "-":
		total = l - r
	case leftSpan && a.Op == "*":
		n, ok := count(a.R)
		if !ok {
			return e
		}
		total = l * n
	case rightSpan && a.Op == "*":
		n, ok := count(a.L)
		if !ok {
			return e
		}
		total = r * n
	default:
		return e
	}
	if total <= 0 {
		return e
	}
	for _, unit := range []string{"d", "h", "m", "s"} {
		if size := unitSeconds[unit]; total%size == 0 {
			return &plan.Lit{Span: a.Span, Kind: plan.Duration, Text: strconv.Itoa(total/size) + unit}
		}
	}
	return e
}

// fieldPatterns are what stands before and after a sought value in the
// expression that tests for it.
var fieldPatterns = map[plan.MatchKind][2]string{
	plan.Contains: {"", ""}, plan.Prefix: {"^", ""}, plan.Suffix: {"", "$"},
	plan.Term:       {"(^|" + notTerm + ")", "($|" + notTerm + ")"},
	plan.TermPrefix: {"(^|" + notTerm + ")", ""},
	plan.TermSuffix: {"", "($|" + notTerm + ")"},
}

// fieldMatch tests for the text another value holds: it is escaped, so that
// none of its characters means anything to match.
func (p *printer) fieldMatch(x piece, m *plan.Match, before, after string) (piece, *emit.Cannot) {
	v, no := p.value(m.Pattern)
	if no != nil {
		return v, no
	}
	if m.CI {
		before = "(?i)" + before
	}
	var parts []string
	if before != "" {
		parts = append(parts, quote(before))
	}
	p.note(m.Span, "missing-values", "Without a value in the field that is sought the test is not met.")
	parts = append(parts, "replace("+v.text+", "+quote(`([^A-Za-z0-9 ])`)+", "+quote(`\\\1`)+")")
	if after != "" {
		parts = append(parts, quote(after))
	}
	return atomic("match(" + x.text + ", " + strings.Join(parts, " . ") + ")"), nil
}

// shift writes a time moved by a signed or computed timespan as one moved by a
// plain one.
func shift(x *plan.Arith) (*plan.Arith, bool) {
	if x.Op != "+" && x.Op != "-" {
		return nil, false
	}
	span, count := x.R, 1
	if a, ok := span.(*plan.Arith); ok && a.Op == "*" {
		if n, ok := intValue(a.L); ok {
			span, count = a.R, n
		}
	}
	l, ok := span.(*plan.Lit)
	if !ok || l.Kind != plan.Duration {
		return nil, false
	}
	text, negative := strings.CutPrefix(l.Text, "-")
	if negative {
		count = -count
	}
	if !relativeUnit.MatchString(text) || count == 0 || span == x.R && !negative {
		return nil, false
	}
	op := x.Op
	if count < 0 {
		count = -count
		op = map[string]string{"+": "-", "-": "+"}[op]
	}
	size, err := strconv.Atoi(text[:len(text)-1])
	if err != nil {
		return nil, false
	}
	plain := &plan.Lit{Span: l.Span, Kind: plan.Duration, Text: strconv.Itoa(size*count) + text[len(text)-1:]}
	return &plan.Arith{Span: x.Span, Op: op, L: x.L, R: plain}, true
}

// urlObject writes a whole parsed address as an object of its members.
func (p *printer) urlObject(c *plan.Call) (piece, bool, *emit.Cannot) {
	if !urlCall(c) {
		return piece{}, false, nil
	}
	var parts []string
	for _, name := range []string{"Scheme", "Host", "Port", "Path"} {
		member, _, no := p.urlMember(&plan.Index{Span: c.Span, X: c, Key: &plan.Lit{Span: c.Span, Kind: plan.String, Text: name}})
		if no != nil {
			return piece{}, true, no
		}
		parts = append(parts, quote(name), member.text)
	}
	return atomic("json_object(" + strings.Join(parts, ", ") + ")"), true, nil
}

// pathParts match, in the first group, a member of a file path.
var pathParts = map[string]string{
	"Filename":      `^(?:.*[\\/])?([^\\/]*)$`,
	"DirectoryPath": `^(.*)[\\/][^\\/]*$`,
	"Extension":     `^.*\.([^.\\/]*)$`,
}

// pathMember writes one member of parse_path.
func (p *printer) pathMember(x *plan.Index) (piece, bool, *emit.Cannot) {
	c, ok := x.X.(*plan.Call)
	key, lit := stringLit(x.Key)
	if !ok || !lit || !kqlNamed(c, "parse_path", 1) {
		return piece{}, false, nil
	}
	if pathParts[key] == "" {
		if slices.Contains(pathMembers, key) {
			return piece{}, false, nil
		}
		return p.noMember(x.Span, "parse_path", key), true, nil
	}
	p.note(x.Span, "function-nuance", "The "+key+" is read by the separators of the path; a path without the part gives nothing.")
	v, no := p.value(c.Args[0])
	pattern := pathParts[key]
	return atomic("if(match(" + v.text + ", " + quote(pattern) + "), replace(" + v.text + ", " + quote(pattern) + ", " + quote(`\1`) + "), null())"), true, no
}
