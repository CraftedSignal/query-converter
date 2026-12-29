// Package carry writes and reads carriers: the fixed comment format in which
// a translation keeps the parts of the source that the target language cannot
// say. The format is readable for a person and exact for a machine, so that
// translating the output again restores the carried text byte for byte.
//
// KQL and EQL (line comments):
//
//	// NOT TRANSLATED (spl, no-equivalent, transaction): KQL has no equivalent for this step.
//	// > transaction host maxspan=5m
//
// SPL (one block comment):
//
//	```NOT TRANSLATED (kql, not-mapped, mv-apply): no translation rule for this step yet.
//	> mv-apply x on (where x > 1)```
//
// A part that is not lost but set aside has its own first word: DATA SOURCE,
// TIME RANGE, RULE METADATA, DISPLAY ONLY, NO EFFECT.
//
// Sigma keeps carried parts under the top-level key SigmaKey. LEQL and FQL
// have no comment syntax: their carried parts travel in the response only.
package carry

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// SigmaKey is the top-level key of a Sigma rule that holds carried parts.
const SigmaKey = "x-untranslated"

// SigmaEntry is one item of the list under SigmaKey.
type SigmaEntry struct {
	Language string `yaml:"language"`
	Reason   string `yaml:"reason"`
	What     string `yaml:"what,omitempty"`
	Text     string `yaml:"text"`
}

const (
	headNotTranslated = "NOT TRANSLATED"
	headSource        = "DATA SOURCE"
	headMetadata      = "RULE METADATA"
	headDisplay       = "DISPLAY ONLY"
	headNoEffect      = "NO EFFECT"
	headTimeRange     = "TIME RANGE"
	headPartial       = "PARTIAL TRANSLATION:"
	escapedMark       = "escaped"
	bodyMark          = ">"
)

var names = map[string]string{plan.KQL: "KQL", plan.SPL: "SPL", plan.EQL: "EQL", plan.LEQL: "LEQL", plan.FQL: "FQL", plan.Sigma: "Sigma"}

// Name returns the display name of a language.
func Name(lang string) string {
	if name, ok := names[lang]; ok {
		return name
	}
	return lang
}

// InText reports whether carried parts are written into the target text.
// For LEQL and FQL they are returned beside it.
func InText(target string) bool { return target != plan.LEQL && target != plan.FQL }

// Explain says in one sentence why a part with this reason is kept as text
// in a result for target: the words a carrier has after its colon. It is ""
// for a reason that needs none.
func Explain(target string, reason plan.Reason) string { return ExplainPart(target, reason, "") }

// ExplainPart includes a proved construct-specific representation boundary.
func ExplainPart(target string, reason plan.Reason, what string) string {
	if target == plan.KQL && reason == plan.NotMapped && what == plan.WhatNamedFillnull {
		return "A faithful translation preserving fillnull's null, empty-string and event-set schema behavior has not been proved for this step."
	}
	if target == plan.KQL && what == plan.WhatStringPresence {
		switch reason {
		case plan.NoEquivalent:
			return "KQL string columns cannot distinguish source missing or null values from present empty strings for this step."
		case plan.NotMapped:
			return "A faithful translation preserving source null and empty-string behavior has not been proved for this step."
		}
	}
	switch reason {
	case plan.NoEquivalent:
		return Name(target) + " has no equivalent for this step."
	case plan.NotMapped:
		return "no translation rule for this step yet."
	case plan.Unreadable:
		return "this part could not be read."
	case plan.External:
		return "it needs a definition that is not in the query."
	case plan.DataSource:
		return "replace the placeholder with your data source."
	case plan.Display:
		return "it only changes how results are shown."
	case plan.NoEffect:
		return "by its usual definition this step changes nothing."
	case plan.TimeRange:
		return "set this time range on the search."
	}
	return ""
}

var whatUnsafe = regexp.MustCompile(`[^A-Za-z0-9_:.=\-]`)

func safeWhat(what string) string {
	what = whatUnsafe.ReplaceAllString(what, "_")
	if what == escapedMark {
		what += "_"
	}
	return what
}

// needsEscape reports whether text could end or break its comment: a line
// break other than \n for a line comment; for an SPL block three backticks,
// or a backtick at the end, which would join the closing three.
func needsEscape(target, text string) bool {
	if target == plan.SPL {
		return strings.Contains(text, "```") || strings.HasSuffix(text, "`")
	}
	return strings.ContainsAny(text, "\r\f\v\u0085\u2028\u2029")
}

func escape(target, text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		risky := c == '%' || c == '\r' || c == '\f' || c == '\v' || c >= 0x80
		if target == plan.SPL {
			risky = c == '%' || c == '`'
		}
		if risky {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func unescape(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '%' && i+2 < len(text) {
			var c byte
			if _, err := fmt.Sscanf(text[i+1:i+3], "%02X", &c); err == nil {
				b.WriteByte(c)
				i += 2
				continue
			}
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// head builds the first line of a carrier, without comment markers.
func head(target string, c plan.Carried, escaped bool) string {
	word := headNotTranslated
	fields := []string{c.Lang}
	switch c.Reason {
	case plan.DataSource:
		word = headSource
	case plan.Metadata:
		word = headMetadata
	case plan.Display:
		word = headDisplay
	case plan.NoEffect:
		word = headNoEffect
	case plan.TimeRange:
		word = headTimeRange
	default:
		fields = append(fields, string(c.Reason))
	}
	if c.What != "" {
		fields = append(fields, safeWhat(c.What))
	}
	if escaped {
		fields = append(fields, escapedMark)
	}
	out := word + " (" + strings.Join(fields, ", ") + ")"
	if why := ExplainPart(target, c.Reason, c.What); why != "" {
		out += ": " + why
	}
	return out
}

// Encode returns the carrier for c as it appears in target text, without a
// trailing line break. A part with reason Comment becomes a plain comment.
// For Sigma only comments have a text form; carried parts go under SigmaKey.
// For LEQL and FQL the result is "".
func Encode(target string, c plan.Carried) string {
	if !InText(target) {
		return ""
	}
	if c.Reason == plan.Comment {
		text := c.Text
		// A comment from another language gets the usual space after a
		// line-comment marker. A comment of this language stays as written.
		if c.Lang != target && target != plan.SPL && text != "" && text[0] != ' ' && text[0] != '\t' {
			text = " " + text
		}
		return comment(target, text)
	}
	if target == plan.Sigma {
		return ""
	}
	text, escaped := c.Text, needsEscape(target, c.Text)
	if escaped {
		text = escape(target, text)
	}
	lines := strings.Split(text, "\n")
	if target == plan.SPL {
		for i, line := range lines {
			lines[i] = bodyLine(line)
		}
		return "```" + head(target, c, escaped) + "\n" + strings.Join(lines, "\n") + "```"
	}
	out := []string{"// " + head(target, c, escaped)}
	for _, line := range lines {
		out = append(out, "// "+bodyLine(line))
	}
	return strings.Join(out, "\n")
}

// Beside returns the carried parts of a result as one text, for a target
// whose own text cannot hold them: each part under the first line it would
// have in a carrier, its lines marked as verbatim, in the order given.
// Comments of the source are not parts. It is "" for a target that holds
// carriers in its text, and when nothing is carried.
func Beside(target string, carried []plan.Carried) string {
	if InText(target) {
		return ""
	}
	var out []string
	for _, c := range carried {
		if c.Reason == plan.Comment {
			continue
		}
		out = append(out, head(target, c, false))
		for _, line := range strings.Split(c.Text, "\n") {
			out = append(out, bodyLine(line))
		}
	}
	return strings.Join(out, "\n")
}

// bodyLine marks one verbatim line of carried text. Only an empty line loses
// the space after the mark, so that trailing spaces of the text survive.
func bodyLine(line string) string {
	if line == "" {
		return bodyMark
	}
	return bodyMark + " " + line
}

// comment writes a plain comment in the target's syntax. A comment whose own
// text would read as a carrier line gets one more leading space.
func comment(target, text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		line = strings.Map(func(r rune) rune {
			switch r {
			case '\r', '\f', '\v', '\u0085', '\u2028', '\u2029':
				return ' '
			}
			return r
		}, line)
		for isCarrierLine(line) {
			line = " " + line
		}
		lines[i] = line
	}
	switch target {
	case plan.SPL:
		// A backtick next to the marker would join it, so a space goes between.
		body := strings.ReplaceAll(strings.Join(lines, "\n"), "```", "` ` `")
		if strings.HasPrefix(body, "`") {
			body = " " + body
		}
		if strings.HasSuffix(body, "`") {
			body += " "
		}
		return "```" + body + "```"
	case plan.Sigma:
		for i, line := range lines {
			lines[i] = "#" + line
		}
	default:
		for i, line := range lines {
			lines[i] = "//" + line
		}
	}
	return strings.Join(lines, "\n")
}

var headLine = regexp.MustCompile(`^ ?(` + headNotTranslated + `|` + headSource + `|` + headMetadata + `|` + headDisplay + `|` + headNoEffect + `|` + headTimeRange + `) \(([^()]*)\)(?:: .*)?$`)

func isBody(content string) (string, bool) {
	content = strings.TrimPrefix(content, " ")
	if content == bodyMark {
		return "", true
	}
	if strings.HasPrefix(content, bodyMark+" ") {
		return content[len(bodyMark)+1:], true
	}
	return "", false
}

func isCarrierLine(content string) bool {
	if _, ok := isBody(content); ok {
		return true
	}
	return headLine.MatchString(content) || strings.HasPrefix(strings.TrimPrefix(content, " "), headPartial)
}

// Header returns the first line of a partial result in the target's comment
// syntax, with a trailing line break. It is "" when nothing lossy is carried
// or the target has no comments.
func Header(target string, carried []plan.Carried) string {
	count := 0
	var whats []string
	times := map[string]int{}
	for _, c := range carried {
		if !c.Reason.Lossy() {
			continue
		}
		count++
		if what := safeWhat(c.What); what != "" {
			if times[what] == 0 {
				whats = append(whats, what)
			}
			times[what]++
		}
	}
	if count == 0 || !InText(target) {
		return ""
	}
	// The most frequent kinds first, then by name: the line must not depend
	// on the order of the parts, which differs between a first writing and a
	// writing of what was read back.
	sort.Slice(whats, func(i, j int) bool {
		if times[whats[i]] != times[whats[j]] {
			return times[whats[i]] > times[whats[j]]
		}
		return whats[i] < whats[j]
	})
	if len(whats) > 5 {
		whats = whats[:5]
	}
	text := headPartial + " 1 part is not translated"
	if count > 1 {
		text = fmt.Sprintf("%s %d parts are not translated", headPartial, count)
	}
	if len(whats) > 0 {
		text += " (" + strings.Join(whats, ", ") + ")"
	}
	switch target {
	case plan.SPL:
		return "```" + text + ". Each is kept below in a NOT TRANSLATED comment at its place.```\n"
	case plan.Sigma:
		return "# " + text + ". Each is kept under " + SigmaKey + ".\n"
	}
	return "// " + text + ". Each is kept below in a NOT TRANSLATED comment at its place.\n"
}

// Item is one decoded comment or carrier.
type Item struct {
	// Header is set for the partial-result header line. A reader drops it.
	Header bool
	// Node is a carried part (Carrier set) or a plain comment (reason
	// Comment, Text is the comment without its marker). Its Span is zero: the
	// reader sets it.
	Node *plan.Opaque
	// From and To give the range [From, To) of the input lines the item
	// covers, for Lines.
	From, To int
}

func parseHead(content string) (*plan.Opaque, bool, bool) {
	m := headLine.FindStringSubmatch(content)
	if m == nil {
		return nil, false, false
	}
	fields := strings.Split(m[2], ", ")
	node := &plan.Opaque{Lang: fields[0], Carrier: true}
	rest := fields[1:]
	switch m[1] {
	case headSource:
		node.Reason = plan.DataSource
	case headMetadata:
		node.Reason = plan.Metadata
	case headDisplay:
		node.Reason = plan.Display
	case headNoEffect:
		node.Reason = plan.NoEffect
	case headTimeRange:
		node.Reason = plan.TimeRange
	default:
		if len(rest) == 0 {
			return nil, false, false
		}
		node.Reason = plan.Reason(rest[0])
		if !node.Reason.Lossy() {
			return nil, false, false
		}
		rest = rest[1:]
	}
	escaped := false
	if n := len(rest); n > 0 && rest[n-1] == escapedMark {
		escaped, rest = true, rest[:n-1]
	}
	if len(rest) == 1 {
		node.What = rest[0]
	} else if len(rest) > 1 {
		return nil, false, false
	}
	if _, known := names[node.Lang]; !known {
		return nil, false, false
	}
	return node, escaped, true
}

// Lines decodes a run of consecutive line comments. contents holds, for each
// line, the text after the comment marker ("//" for KQL and EQL, "#" for
// Sigma). Every input line belongs to exactly one item.
func Lines(contents []string) []Item {
	var out []Item
	for i := 0; i < len(contents); {
		content := contents[i]
		if strings.HasPrefix(strings.TrimPrefix(content, " "), headPartial) {
			out = append(out, Item{Header: true, From: i, To: i + 1})
			i++
			continue
		}
		if node, escaped, ok := parseHead(content); ok {
			var body []string
			j := i + 1
			for ; j < len(contents); j++ {
				line, ok := isBody(contents[j])
				if !ok {
					break
				}
				body = append(body, line)
			}
			if len(body) > 0 {
				node.Text = strings.Join(body, "\n")
				if escaped {
					node.Text = unescape(node.Text)
				}
				out = append(out, Item{Node: node, From: i, To: j})
				i = j
				continue
			}
		}
		out = append(out, Item{Node: &plan.Opaque{Reason: plan.Comment, Text: content}, From: i, To: i + 1})
		i++
	}
	return out
}

// Block decodes the content of one block comment (SPL: the text between the
// triple backticks).
func Block(content string) Item {
	if strings.HasPrefix(content, headPartial) {
		return Item{Header: true}
	}
	first, rest, found := strings.Cut(content, "\n")
	if node, escaped, ok := parseHead(first); ok && found {
		lines := strings.Split(rest, "\n")
		body := make([]string, 0, len(lines))
		for _, line := range lines {
			text, ok := isBody(line)
			if !ok {
				body = nil
				break
			}
			body = append(body, text)
		}
		if body != nil {
			node.Text = strings.Join(body, "\n")
			if escaped {
				node.Text = unescape(node.Text)
			}
			return Item{Node: node}
		}
	}
	return Item{Node: &plan.Opaque{Reason: plan.Comment, Text: content}}
}
