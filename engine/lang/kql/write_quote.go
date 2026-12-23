package kql

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// reserved are the words a column cannot be named by without brackets: the
// keywords of KQL that its parsers do not take as a name.
var reserved = words("access alias and anti asc bag_pack bagexpansion between by case consume contains contains_cs " +
	"datascope datatable declare decodeblocks desc edges endswith endswith_cs externaldata facet false find first " +
	"fork full fullouter getschema graph-match graph-shortest-paths graph-to-table has has_all has_any has_cs " +
	"hasprefix hasprefix_cs hassuffix hassuffix_cs iff iif in innerunique invoke isfuzzy last leftanti leftouter " +
	"leftsemi limit make_list make_set make-graph make-series matches materialize mv-apply mv-expand nodes not null " +
	"nulls on or order others output pack pack_all pack_array partition pattern restrict rightanti rightouter " +
	"rightsemi sample scan search semi serialize startswith startswith_cs toscalar true typeof view where with " +
	"with_itemindex with_match_id withsource")

func identifier(name string) bool {
	for i, r := range name {
		if !(r == '_' || r < utf8.RuneSelf && unicode.IsLetter(r) || i > 0 && r < utf8.RuneSelf && unicode.IsDigit(r)) {
			return false
		}
	}
	return name != "" && !reserved[name]
}

// dottedPath reports whether name is identifiers joined by dots.
func dottedPath(name string) bool {
	for _, part := range strings.Split(name, ".") {
		if !identifier(part) {
			return false
		}
	}
	return true
}

var bracketQuoter = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

// bracket writes a name that is not a plain identifier.
func bracket(name string) string { return "['" + bracketQuoter.Replace(name) + "']" }

var quoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

// quote writes a string literal.
func quote(s string) string { return `"` + quoter.Replace(s) + `"` }

// columnName writes the name of a column: in brackets when it is not a plain
// identifier. A dot belongs to the name.
func columnName(name string) string {
	if identifier(name) {
		return name
	}
	return bracket(name)
}
