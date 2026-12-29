package sigma

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// The kind of every byte of the text.
const (
	byteContent = iota
	byteComment
	byteSyntax // document marker, directive or byte order mark
)

const byteOrderMark = "\uFEFF"

// source maps yaml.v3 nodes back to byte offsets of the text.
type source struct {
	text         string
	lines        []int // byte offset at which each line starts
	kind         []byte
	commentSpans []plan.Span // from the "#" to the end of the line
	markers      []plan.Span // "---", "..." and directives
}

func newSource(text string, nodes []*yaml.Node) *source {
	s := &source{text: text, kind: make([]byte, len(text))}
	first := 0
	if strings.HasPrefix(text, byteOrderMark) {
		first = len(byteOrderMark)
		s.mark(0, first, byteSyntax)
	}
	s.lines = []int{first}
	for i := first; i < len(text); {
		if n := breakAt(text, i); n > 0 {
			i += n
			s.lines = append(s.lines, i)
			continue
		}
		i++
	}
	quoted, folded := map[int]byte{}, map[int]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			switch {
			case n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0:
				at := s.afterProperties(s.offset(n))
				if at < len(text) {
					quoted[at] = text[at]
				}
			case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
				folded[s.afterProperties(s.offset(n))] = true
			}
		}
		for _, child := range n.Content {
			walk(child)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	s.scan(quoted, folded)
	return s
}

// breakAt returns the length of the YAML line break at i, or 0.
func breakAt(text string, i int) int {
	switch text[i] {
	case '\n':
		return 1
	case '\r':
		if i+1 < len(text) && text[i+1] == '\n' {
			return 2
		}
		return 1
	case 0xC2:
		if strings.HasPrefix(text[i:], "\u0085") {
			return 2
		}
	case 0xE2:
		if strings.HasPrefix(text[i:], "\u2028") || strings.HasPrefix(text[i:], "\u2029") {
			return 3
		}
	}
	return 0
}

// scan finds the comments and the document markers.
func (s *source) scan(quoted map[int]byte, folded map[int]bool) {
	text := s.text
	pending := false // a block scalar starts at the end of this line
	line := 0
	for i := s.lines[0]; i < len(text); {
		if n := breakAt(text, i); n > 0 {
			i += n
			line++
			if pending {
				pending = false
				i = s.skipBlock(line)
				line = s.lineOf(i)
			}
			continue
		}
		atStart := i == s.lines[line]
		if q, ok := quoted[i]; ok {
			i = closingQuote(text, i, q)
			line = s.lineOf(i)
			continue
		}
		switch {
		case folded[i]:
			pending = true
		case atStart && isMarker(text[i:]):
			s.addMarker(plan.Span{Start: i, End: i + 3})
			i += 3
			continue
		case atStart && text[i] == '%':
			end := s.lineEnd(i)
			s.addMarker(plan.Span{Start: i, End: end})
			i = end
			continue
		case text[i] == '#' && (atStart || text[i-1] == ' ' || text[i-1] == '\t'):
			end := s.lineEnd(i)
			s.commentSpans = append(s.commentSpans, plan.Span{Start: i, End: end})
			s.mark(i, end, byteComment)
			i = end
			continue
		}
		i++
	}
}

func (s *source) addMarker(span plan.Span) {
	s.markers = append(s.markers, span)
	s.mark(span.Start, span.End, byteSyntax)
}

func (s *source) mark(from, to int, kind byte) {
	for i := from; i < to; i++ {
		s.kind[i] = kind
	}
}

func isMarker(rest string) bool {
	if !strings.HasPrefix(rest, "---") && !strings.HasPrefix(rest, "...") {
		return false
	}
	return len(rest) == 3 || strings.IndexByte(" \t\r\n", rest[3]) >= 0
}

// skipBlock returns the offset after the content of a block scalar whose
// indicator ends the line before line.
func (s *source) skipBlock(line int) int {
	parent := s.indent(line - 1)
	content := -1
	for ; line < len(s.lines); line++ {
		start, end := s.lines[line], s.lineEnd(s.lines[line])
		if strings.TrimSpace(s.text[start:end]) == "" {
			continue
		}
		indent := s.indent(line)
		if content < 0 {
			if indent <= parent {
				return start
			}
			content = indent
		}
		if indent < content {
			return start
		}
	}
	return len(s.text)
}

func (s *source) indent(line int) int {
	n := 0
	for i := s.lines[line]; i < len(s.text) && s.text[i] == ' '; i++ {
		n++
	}
	return n
}

func closingQuote(text string, open int, quote byte) int {
	for i := open + 1; i < len(text); i++ {
		switch {
		case quote == '"' && text[i] == '\\':
			i++
		case text[i] != quote:
		case quote == '\'' && i+1 < len(text) && text[i+1] == '\'':
			i++
		default:
			return i + 1
		}
	}
	return len(text)
}

// lineOf returns the index of the line that holds offset.
func (s *source) lineOf(offset int) int {
	return sort.Search(len(s.lines), func(i int) bool { return s.lines[i] > offset }) - 1
}

func (s *source) lineEnd(offset int) int {
	for i := offset; i < len(s.text); i++ {
		if breakAt(s.text, i) > 0 {
			return i
		}
	}
	return len(s.text)
}

// offset returns the byte offset of a node; yaml.v3 counts columns in runes.
func (s *source) offset(n *yaml.Node) int {
	line := min(max(n.Line-1, 0), len(s.lines)-1)
	at := s.lines[line]
	for column := 1; column < n.Column && at < len(s.text); column++ {
		_, width := utf8.DecodeRuneInString(s.text[at:])
		at += width
	}
	return at
}

// afterProperties skips the tag and anchor in front of a node.
func (s *source) afterProperties(at int) int {
	for at < len(s.text) && (s.text[at] == '&' || s.text[at] == '!') {
		for at < len(s.text) && !isSpace(s.text[at]) {
			at++
		}
		for at < len(s.text) && isSpace(s.text[at]) {
			at++
		}
	}
	return at
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

// contentStart is the first byte of [from, to) that is neither white space nor
// a comment nor document syntax.
func (s *source) contentStart(from, to int) int {
	for from < to && (isSpace(s.text[from]) || s.kind[from] != byteContent) {
		from++
	}
	return from
}

// contentEnd is the end of the last such byte.
func (s *source) contentEnd(from, to int) int {
	for to > from && (isSpace(s.text[to-1]) || s.kind[to-1] != byteContent) {
		to--
	}
	return to
}

// dashBefore returns the offset of the "-" that introduces the block sequence
// item at offset.
func (s *source) dashBefore(offset int) int {
	for i := offset - 1; i >= 0; i-- {
		if s.text[i] == '-' && s.kind[i] == byteContent {
			return i
		}
		if !isSpace(s.text[i]) && s.kind[i] == byteContent {
			break
		}
	}
	return offset
}

func (s *source) slice(span plan.Span) string { return s.text[span.Start:span.End] }

// wholeLine says whether only white space stands before span on its line.
func (s *source) wholeLine(span plan.Span) bool {
	return strings.TrimSpace(s.text[s.lines[s.lineOf(span.Start)]:span.Start]) == ""
}
