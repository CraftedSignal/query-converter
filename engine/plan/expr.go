package plan

// Expr is a value or a test.
type Expr interface {
	Pos() Span
	expr()
}

// Field reads one exact field of the row. Name is exactly as written, without
// the source's quoting; dots inside a name are literal characters.
type Field struct {
	Span
	Name string
	// Optional: the source marks the field as possibly absent from the schema
	// (EQL ?field). The meaning per row is the same; only a writer for that
	// language uses it.
	Optional bool
	// NoLet marks a field reference whose lexical binding has already been
	// resolved by the reader. Later plan-level let inlining must preserve it.
	NoLet bool `json:"-"`
}

// AnyField stands for the whole event as text. It is the subject of a
// free-text search term (SPL bare terms, Sigma keywords, KQL search).
type AnyField struct{ Span }

// EventTime reads the time of the event. A reader uses it for its language's
// event-time field (SPL _time, EQL @timestamp, KQL TimeGenerated and
// Timestamp) and for constructs that use the time without naming a field
// (SPL earliest=, LEQL timeslice, FQL timerange). Where a plan names that
// field instead of reading it, the name is TimeName; Finish sets both.
// A writer spells it as its language's event-time field or, where the schema
// decides the name (KQL), as the usual one with the note "assumed-definition".
type EventTime struct{ Span }

// LitKind is the type of a literal.
type LitKind int

const (
	String LitKind = iota // Text is the decoded value
	Int                   // Text is the digits as written, with sign
	Float                 // Text is the number as written
	Bool                  // Text is "true" or "false"
	Null
	Time     // Text is the timestamp as written (ISO 8601 where the source allows)
	Duration // Text is <number><unit>, unit one of ms s m h d w
)

// Lit is a literal value.
type Lit struct {
	Span
	Kind LitKind
	Text string
}

// And is true when every item is true.
type And struct {
	Span
	Items []Expr
}

// Or is true when at least one item is true.
type Or struct {
	Span
	Items []Expr
}

// Not is true when X is false. With Strict set it is true only when every
// field X reads is present and X is false.
type Not struct {
	Span
	X      Expr
	Strict bool
}

// CmpOp is a comparison. "Not equal" is written as Not(Cmp{Eq}).
type CmpOp string

const (
	Eq CmpOp = "eq"
	Lt CmpOp = "lt"
	Le CmpOp = "le"
	Gt CmpOp = "gt"
	Ge CmpOp = "ge"
)

// Cmp compares two values. It is false when either side is missing. CI makes
// a string equality ignore case.
type Cmp struct {
	Span
	Op   CmpOp
	L, R Expr
	CI   bool
}

// MatchKind is a kind of string test.
type MatchKind string

const (
	Contains MatchKind = "contains" // Pattern occurs anywhere in X
	Prefix   MatchKind = "prefix"   // X starts with Pattern
	Suffix   MatchKind = "suffix"   // X ends with Pattern
	// Term: Pattern occurs in X as a whole term, bounded by non-alphanumeric
	// characters or the ends (KQL has). TermPrefix and TermSuffix: a term of X
	// starts or ends with Pattern (hasprefix, hassuffix).
	Term       MatchKind = "term"
	TermPrefix MatchKind = "termprefix"
	TermSuffix MatchKind = "termsuffix"
	// Glob: the whole of X matches the wildcard pattern in Glob.
	Glob MatchKind = "glob"
	// Regex: Pattern is a regular expression. It may match anywhere in X
	// unless Full is set.
	Regex MatchKind = "regex"
	// CIDR: X is an address inside the network in Pattern.
	CIDR MatchKind = "cidr"
)

// Match is a string test. It is false when X is missing.
type Match struct {
	Span
	Kind MatchKind
	X    Expr
	// Pattern is the text to look for: normally a *Lit of kind String. Unused
	// for Glob.
	Pattern Expr
	// Glob is the pattern for Kind Glob.
	Glob []GlobTok
	CI   bool
	// Full: a Regex must match the whole value (EQL regex), not a part of it.
	Full bool
	// Flavor names the language whose regular-expression dialect Pattern is
	// written in.
	Flavor string
}

// LuceneOperators are the characters that the regular expressions of EQL
// (Lucene's) read as operators when no backslash stands before them and they
// are outside a set of characters: the empty language, any text, both of two
// expressions, a number range or a named expression, anything but, a quoted
// run. Every other dialect reads them as themselves.
const LuceneOperators = `#@&<>~"`

// GlobTok is one piece of a wildcard pattern.
type GlobTok struct {
	// Lit is literal text when Any and One are false.
	Lit string
	Any bool // any run of characters, also none ("*")
	One bool // exactly one character ("?")
}

// In is true when X equals one of Items.
type In struct {
	Span
	X     Expr
	Items []Expr
	CI    bool
}

// InQuery tests X against the values of the single column Sub returns. It is
// true when X equals one of them or, with Kind set, when X matches one of
// them in that way (Term for KQL "has_any (table)", Contains for an SPL
// subsearch that returns wildcard patterns).
type InQuery struct {
	Span
	X   Expr
	Sub *Pipeline
	CI  bool
	// Kind is "" for equality, otherwise Term, Contains, Prefix or Suffix
	// with the value of the sub-query as the pattern.
	Kind MatchKind
}

// IsNull is true when X is missing or null.
type IsNull struct {
	Span
	X Expr
}

// IsEmpty is true when X is missing, null or the empty string.
type IsEmpty struct {
	Span
	X Expr
}

// Arith is binary arithmetic. Op is one of + - * / %.
type Arith struct {
	Span
	Op   string
	L, R Expr
}

// Neg is arithmetic negation.
type Neg struct {
	Span
	X Expr
}

// Call is a function call. Fn is a canonical name from funcs.go with the
// argument order documented there, or "" when the reader has no mapping for
// the function; Native is always the name as written and Lang its language.
// A writer that has no spelling for Fn, or that sees Fn == "" from another
// language, cannot write the step (reason NotMapped, What "fn:<Native>").
type Call struct {
	Span
	Fn     string
	Native string
	Lang   string
	Args   []Expr
}

// Index reads one member or position from a structured value. KQL X[Key] and
// X.Key accessors use Index even when X is a Field; dots inside a string key
// stay part of that one key. Key is commonly a Lit of kind String or Int.
type Index struct {
	Span
	X   Expr
	Key Expr
}

// Star is the "all fields" argument (count(*), arg_max(t, *)).
type Star struct{ Span }

// Scalar is a sub-query used as a single value (KQL toscalar).
type Scalar struct {
	Span
	Sub *Pipeline
}

// OpaqueExpr is a part of an expression kept as text. A step that contains
// one cannot be written natively in another language, with one exception: a
// filter whose condition is an And may carry the opaque items and keep the
// rest (emit handles this).
type OpaqueExpr struct {
	Span
	Lang   string
	Text   string
	Reason Reason
	What   string
}

func (*Field) expr()      {}
func (*AnyField) expr()   {}
func (*EventTime) expr()  {}
func (*Lit) expr()        {}
func (*And) expr()        {}
func (*Or) expr()         {}
func (*Not) expr()        {}
func (*Cmp) expr()        {}
func (*Match) expr()      {}
func (*In) expr()         {}
func (*InQuery) expr()    {}
func (*IsNull) expr()     {}
func (*IsEmpty) expr()    {}
func (*Arith) expr()      {}
func (*Neg) expr()        {}
func (*Call) expr()       {}
func (*Index) expr()      {}
func (*Star) expr()       {}
func (*Scalar) expr()     {}
func (*OpaqueExpr) expr() {}

// Str, Num and friends build literals without a span, for readers that
// rewrite a construct into several nodes.
func Str(s string) *Lit { return &Lit{Kind: String, Text: s} }

// F builds a field reference without a span.
func F(name string) *Field { return &Field{Name: name} }

// AndOf builds a conjunction: nested Ands are flattened and a single item is
// returned as itself. With no items it returns nil.
func AndOf(items ...Expr) Expr { return join(true, items) }

// OrOf builds a disjunction the same way.
func OrOf(items ...Expr) Expr { return join(false, items) }

func join(and bool, items []Expr) Expr {
	var flat []Expr
	for _, item := range items {
		switch x := item.(type) {
		case nil:
			continue
		case *And:
			if and {
				flat = append(flat, x.Items...)
				continue
			}
		case *Or:
			if !and {
				flat = append(flat, x.Items...)
				continue
			}
		}
		flat = append(flat, item)
	}
	switch len(flat) {
	case 0:
		return nil
	case 1:
		return flat[0]
	}
	if and {
		return &And{Items: flat}
	}
	return &Or{Items: flat}
}

// NotOf negates x. A double negation of the same strictness is removed.
func NotOf(x Expr) Expr {
	if n, ok := x.(*Not); ok && !n.Strict {
		return n.X
	}
	return &Not{X: x}
}
