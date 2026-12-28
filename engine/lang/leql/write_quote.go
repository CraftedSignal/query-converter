package leql

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// A key written bare: an identifier of the LEQL grammar that does not start
// with a digit or a hyphen.
var bareKeyRe = regexp.MustCompile(`^[\p{L}_#][\p{L}\p{M}\p{N}_-]*(\.[\p{L}\p{M}\p{N}_-]+)*$`)

// Words that mean something else where a key stands.
var reservedKeys = map[string]bool{
	clWhere: true, clSelect: true, clGroupby: true, "group_by": true, clHaving: true, clCalculate: true,
	clSort: true, clLimit: true, clTimeslice: true, "and": true, "or": true, "not": true,
	"contains": true, "icontains": true, "in": true, "iin": true, wrapNocase: true, "average": true,
	"unique": true, fnPercentile: true, "pctl": true, "standarddeviation": true,
	"asc": true, "desc": true, "ascending": true, "descending": true,
}

func bareKey(name string) bool {
	return bareKeyRe.MatchString(name) && !reservedKeys[strings.ToLower(name)]
}

// key spells a field name. LEQL has no field of its own for the time of the
// entry: it is written with the source's name for it (W6a).
func (out *writer) key(name string) (string, *emit.Cannot) {
	if name == plan.TimeName {
		if out.q.TimeField == "" {
			return "", emit.No(plan.NotMapped, "event-time")
		}
		name = out.q.TimeField
	}
	if bareKey(name) {
		return name, nil
	}
	for _, delimiter := range []byte{'"', '\''} {
		if fits(name, delimiter) {
			return string(delimiter) + name + string(delimiter), nil
		}
	}
	return "", emit.No(plan.NotMapped, "field-name")
}

// fits reports whether s can stand between two delimiters. LEQL keeps the
// content as written, so nothing can be escaped that is not escaped already.
func fits(s string, delimiter byte) bool {
	i := 0
	for i < len(s) {
		switch s[i] {
		case delimiter, '\n', '\r':
			return false
		case '\\':
			i++
		}
		i++
	}
	return i == len(s)
}

// quote spells a string value, with triple quotes when neither plain quote
// can hold it.
func quote(s string) (string, *emit.Cannot) {
	for _, delimiter := range []byte{'"', '\''} {
		if fits(s, delimiter) {
			return string(delimiter) + s + string(delimiter), nil
		}
	}
	for _, delimiter := range []string{tripleDq, tripleSq} {
		if strings.Index(s+delimiter, delimiter) == len(s) {
			return delimiter + s + delimiter, nil
		}
	}
	return "", emit.No(plan.NotMapped, "quoting")
}

// slashed writes a pattern between slashes, escaping the slashes and line
// breaks that stand unescaped in it.
func slashed(pattern string) string {
	var b strings.Builder
	b.WriteByte('/')
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '\\':
			b.WriteByte(c)
			if i+1 < len(pattern) {
				i++
				b.WriteByte(pattern[i])
			}
		case '/':
			b.WriteString(`\/`)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('/')
	return b.String()
}
