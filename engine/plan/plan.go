// Package plan is the shared model of a query for the total translation tier.
//
// A reader turns source text into a *Query in which every part of the text is
// owned by a node. A writer renders a *Query in its language and carries what
// that language cannot say. Nothing in between drops text: a part that is not
// fully understood becomes an Opaque node that holds its exact text.
//
// Meaning rules that every reader and writer shares:
//
//   - Tests are two-valued. On a missing or null operand every positive test
//     (Cmp, Match, In) is false. Not is plain negation, so Not(Cmp) is true on
//     a missing operand. Not with Strict set is true only when every field the
//     test reads is present and the test is false. Readers use Truth (truth.go)
//     to turn their language's null rules into this form.
//   - String tests are case-sensitive unless CI is set.
//   - Field names are kept exactly as written. A dotted path is one name.
//   - A source step that reads into several stages gives all of them the same
//     Span; a writer writes all of them or carries the step once (see Groups).
package plan

// Span is a half-open byte range [Start, End) in Query.Text. The zero Span
// marks a node a reader made up while rewriting (for example an expanded
// has_any); such a node lives inside a stage that has a real span.
type Span struct{ Start, End int }

// Pos returns the span itself; embedding Span gives every node this method.
func (s Span) Pos() Span { return s }

// Empty reports whether the span covers no bytes.
func (s Span) Empty() bool { return s.End <= s.Start }

// moveTo sets the place of the node that embeds s.
func (s *Span) moveTo(to Span) { *s = to }

// Language names used in Query.Lang, Opaque.Lang and the registry.
const (
	KQL   = "kql"
	SPL   = "spl"
	Sigma = "sigma"
	EQL   = "eql"
	LEQL  = "leql"
	FQL   = "fql"
)

// Reason says why a part is kept as text instead of native target syntax.
type Reason string

const (
	// NoEquivalent: the target language cannot say this.
	NoEquivalent Reason = "no-equivalent"
	// NotMapped: no rule is written for this yet. Work to do.
	NotMapped Reason = "not-mapped"
	// Unreadable: the reader could not parse this part.
	Unreadable Reason = "unreadable"
	// Resource: the source reader stopped because of a resource or time limit.
	// This is distinct from unreadable syntax and blocks conversion before any
	// target writer runs.
	Resource Reason = "resource-limit"
	// InvalidSource: a positive native semantic fact establishes that the
	// authored source is invalid, independently of parser coverage.
	InvalidSource Reason = "invalid-source"
	// External: it needs a definition that is not in the query (a macro, a
	// saved function, a lookup definition).
	External Reason = "external"
	// Metadata: rule metadata. It has no place in a query language and is
	// kept beside the query. No effect on the grade.
	Metadata Reason = "metadata"
	// Comment: a comment of the source. Text is the comment without its
	// delimiters. No effect on the grade.
	Comment Reason = "comment"
	// DataSource: the data-source selector as written. The target gets a
	// placeholder. No effect on the grade.
	DataSource Reason = "source"
	// Display: a step that only changes presentation (KQL render). No effect
	// on the grade.
	Display Reason = "display"
	// NoEffect: a step that changes nothing by its usual definition (an empty
	// tuning macro such as the "<detection>_filter" macros of Splunk security
	// content). Kept as text so that the hook survives. No effect on the grade.
	NoEffect Reason = "no-effect"
	// TimeRange: a test that limits the time of the event (TimeBound), for a
	// target that takes the searched time range beside the query and not in
	// it. Text is the test as written. No effect on the grade; the result
	// has the note "time-range".
	TimeRange Reason = "time-range"
)

// TimeBeside reports whether a language takes the searched time range beside
// the query and has no words for it in the query: an EQL search and a LEQL
// log search get their range from the request, a Sigma rule from the system
// that runs it. A writer for such a language carries a test that limits the
// time of the event with the reason TimeRange.
func TimeBeside(lang string) bool { return lang == EQL || lang == LEQL || lang == Sigma }

// ReturnsEvents reports whether a query in a language returns the matching
// events as they are, with all their fields: the language has no step that
// computes a column from the fields of a row. A step that only shapes the
// result (its columns, their order, the order of the rows) and that such a
// language has no words for takes no event away by being left out. KQL and
// SPL shape their results: a shaping step their writer cannot write is a
// part that is not translated.
func ReturnsEvents(lang string) bool {
	return lang == Sigma || lang == EQL || lang == LEQL || lang == FQL
}

// ConvertsToText reports whether a language has words for the text of a
// value (KQL tostring, SPL tostring, EQL string). A language without them
// tests the value itself where a text test reads it (WithoutTextConversion).
func ConvertsToText(lang string) bool {
	return lang == KQL || lang == SPL || lang == EQL
}

// Lossy reports whether a part carried for this reason makes the result partial.
func (r Reason) Lossy() bool {
	switch r {
	case NoEquivalent, NotMapped, Unreadable, External:
		return true
	}
	return false
}

// WhatStatement is the What of a block that holds a further query of the
// same text. The driver translates it as a query of its own.
const WhatStatement = "statement"

// Query is one source query.
type Query struct {
	Lang string
	Text string
	// Draft is set when the text ends inside a string, a comment, a bracket
	// or an unfinished final step: the user is still typing.
	Draft bool
	// Blocks are the parts that are not steps: rule metadata, comments and
	// decoded carriers with reason Metadata or Comment, in source order.
	Blocks []*Opaque
	// Skipped lists text the reader dropped on purpose: the header line of an
	// earlier partial translation (carry.Item.Header). It counts as owned
	// text and no writer sees it.
	Skipped []Span
	// Notes are assumptions the reader made about text whose meaning the
	// query does not settle (a well-known macro read by its usual
	// definition). They reach the result beside the writer's notes.
	Notes []Note
	// TimeField is the name this query uses for the field that holds the time
	// of the event, "" when it names none. Finish sets it. The plan itself
	// holds EventTime and TimeName instead; a writer whose language has no
	// such field of its own spells them with this name, as it writes every
	// other field name unchanged.
	TimeField string
	Lets      []*Let
	// Root is never nil. An input in which nothing can be read is a Root with
	// a single Opaque stage that holds the whole text with reason Unreadable.
	Root *Pipeline
}

// Pipeline is a data source followed by ordered stages.
type Pipeline struct {
	Span
	Source *Source // never nil in a top-level pipeline
	Stages []Stage
}

// SourceKind says what a pipeline reads from.
type SourceKind int

const (
	// SourceNone: nothing selects the data (LEQL, FQL, EQL "any"), or the
	// text uses this language's own placeholder.
	SourceNone SourceKind = iota
	// SourceNamed: one or more named datasets as written (KQL tables, SPL
	// index and sourcetype terms, Sigma logsource). Several names mean their
	// union.
	SourceNamed
	// SourceUnion: the union of the sub-pipelines in Sub.
	SourceUnion
	// SourceLet: Names[0] is a let binding of this query.
	SourceLet
	// SourceOpaque: a row source the model does not describe (externaldata,
	// makeresults, an unknown macro). Origin holds it with a lossy reason.
	SourceOpaque
	// SourceRows: the rows are written in the query (KQL datatable and
	// print, SPL makeresults with data). Names are the columns and Rows has
	// one list of values per row, in the order of Names. There is no
	// Origin: nothing has to be filled in.
	SourceRows
)

// Source is where a pipeline's rows come from.
type Source struct {
	Span
	Kind  SourceKind
	Names []string
	// Args are the arguments when the source is a call (a function binding or
	// a saved function used as a table).
	Args []Expr
	Sub  []*Pipeline
	// Rows are the rows of a SourceRows.
	Rows [][]Expr
	// Origin is the selector exactly as written in its language. A writer for
	// that language writes Origin.Text back; every other writer emits its
	// placeholder and carries Origin. Nil for SourceNone and SourceUnion.
	Origin *Opaque
}

// Let is a named binding (KQL let).
type Let struct {
	Span
	Name string
	// Expanded records that the source reader successfully replaced a
	// reachable use of this declaration in the emitted query. Merely collecting
	// or attempting to lower a declaration does not set it.
	Expanded bool
	// Params is set for a function binding.
	Params []Param
	// Exactly one of Value, Table and Opaque is set.
	Value  Expr      // scalar value or scalar function body
	Table  *Pipeline // tabular value or tabular function body
	Opaque *Opaque   // the binding could not be read; Text is the whole statement
}

// Param is one parameter of a function binding.
type Param struct {
	Name, Type string
	Default    Expr
}

// Stage is one step of a pipeline.
type Stage interface {
	Pos() Span
	stage()
}

// Filter keeps the rows for which Cond is true.
type Filter struct {
	Span
	Cond Expr
}

// Extend adds or replaces fields. With Sequential set, each value sees the
// fields set to its left (SPL eval); otherwise every value sees the input row
// (KQL extend).
type Extend struct {
	Span
	Sets       []Assign
	Sequential bool
}

// Assign sets one field.
type Assign struct {
	Span
	Name  string
	Value Expr
}

// ProjectMode says what a Project does with the fields it names.
type ProjectMode int

const (
	// Keep: only these fields remain, in this order (KQL project, SPL table
	// and fields). A Col with From set is computed or renamed on the way.
	Keep ProjectMode = iota
	// Drop: these fields are removed (project-away, fields -).
	Drop
	// Rename: Col.From is renamed to Col.Name; other fields stay.
	Rename
	// Reorder: these fields come first; other fields stay (project-reorder).
	Reorder
)

// Project keeps, drops, renames or reorders fields.
type Project struct {
	Span
	Mode ProjectMode
	Cols []Col
}

// Col is one field of a Project or a Lookup output.
type Col struct {
	Span
	// Name is the field as later steps see it. With Glob set, Name is a
	// wildcard pattern over field names ("Processes.*").
	Name string
	// From is the value: nil means the field of the same name. For Rename it
	// is a *Field. With Glob set in a Rename, From is a *Field whose Name is
	// the source pattern.
	From Expr
	Glob bool
}

// AggScope says which rows an Aggregate returns.
type AggScope int

const (
	// PerGroup: one row per group (KQL summarize, SPL stats, LEQL calculate).
	PerGroup AggScope = iota
	// PerRow: every input row is kept and gets the group's values (SPL eventstats).
	PerRow
	// Running: every input row gets the values over the rows so far (SPL streamstats).
	Running
)

// Aggregate groups rows by Keys and computes Aggs. With no Keys it is one
// group over all rows. With no Aggs it returns the distinct key rows.
//
// Rows whose key is missing: the reader records the source behaviour in
// KeepMissing (KQL and LEQL keep them as their own group, SPL stats drops
// them). A writer that cannot match it adds the note "missing-values".
type Aggregate struct {
	Span
	Scope       AggScope
	Keys        []Key
	Aggs        []Agg
	KeepMissing bool
	// Window and SkipCurrent say which rows a Running aggregation takes its
	// values from: the last Window rows ("" means every row so far), without
	// the row itself when SkipCurrent is set. SPL streamstats window=5 is
	// Window "5"; current=f is SkipCurrent; KQL prev(x) is last(x) with
	// Window "1" and SkipCurrent. Both are empty for the other scopes.
	//
	// With keys, the window holds the last Window rows that have the keys
	// of the row (SPL streamstats window=5 global=f by k). AcrossKeys says
	// it is counted over all rows instead, and the aggregation takes those
	// of them that have the row's keys (SPL window=5 by k, where global is
	// true unless the query says otherwise; KQL prev(x) where prev(k) == k).
	// It says nothing without keys or without a window.
	Window      string
	SkipCurrent bool
	AcrossKeys  bool
}

// Key is one group-by key.
type Key struct {
	Span
	// Name is the output field as later steps see it.
	Name string
	// Value is nil for the field of the same name, otherwise the grouping
	// expression (for a time bin: Call{Fn: FnBin, Args: [field, span]}).
	Value Expr
}

// Agg is one aggregate.
type Agg struct {
	Span
	// Name is the output field exactly as later steps of the source refer to
	// it (SPL "count", "dc(user)"; KQL "count_", "dcount_user"). Writers emit
	// an explicit alias so that later steps keep working.
	Name string
	// Fn is a canonical aggregate name from funcs.go, or "" when the reader
	// has no mapping; Native is always the name as written.
	Fn, Native string
	Args       []Expr
	// Cond restricts the rows that count (countif, count(eval(...))).
	Cond Expr
	// Max is the largest number of values a collecting aggregate keeps (KQL
	// make_set(x, 10)), as written; "" when the source sets none.
	Max string
	// Names lists the names of a tuple aggregate (KQL "(t, x) = arg_max(...)").
	// Name is the first of them.
	Names []string
}

// Sort orders rows.
type Sort struct {
	Span
	Keys []SortKey
}

// NullOrder says where rows with a missing sort key go.
type NullOrder int

const (
	// NullsDefault: the source did not say; the language default applies and
	// the reader records it in SortKey.Nulls as First or Last when the
	// language defines it.
	NullsDefault NullOrder = iota
	NullsFirst
	NullsLast
)

// SortKey is one sort key.
type SortKey struct {
	Value Expr
	Desc  bool
	Nulls NullOrder
}

// Limit keeps the first N rows, or the last N with Tail set.
type Limit struct {
	Span
	N    string // decimal digits as written
	Tail bool
}

// Unsorted says that the rows are in no order from here: whatever order a
// step before gave them is gone, and a step after this one that reads the
// order (a limit, the first row of a key, a running value, the list of the
// rows) takes them in any.
//
// The order of rows means the same in every language's plan: a sort states
// it, the items of a list and the matches of a sequence come in one of
// their own, a grouping ends it, and every other step keeps it. A reader
// states the end of an order where its language ends one that the plan
// would keep (Kusto behind a join). A writer never sees the step: a text
// that keeps the order is one of the answers (OrderKept).
type Unsorted struct{ Span }

// Top keeps the first N rows in the order of Keys (KQL top, SPL sort + head
// written as one step).
type Top struct {
	Span
	N    string
	Keys []SortKey
}

// Dedup keeps the first N rows for every distinct combination of Keys, in the
// current row order.
type Dedup struct {
	Span
	Keys []Expr
	N    string // "" means 1
	// KeepMissing: rows in which a key is missing are kept (SPL keepempty=true).
	KeepMissing bool
}

// JoinKind names a join flavour with KQL's names.
type JoinKind string

const (
	JoinInner       JoinKind = "inner"
	JoinInnerUnique JoinKind = "innerunique" // KQL default: left side deduplicated on the keys
	JoinLeftOuter   JoinKind = "leftouter"
	JoinRightOuter  JoinKind = "rightouter"
	JoinFullOuter   JoinKind = "fullouter"
	JoinLeftAnti    JoinKind = "leftanti"
	JoinLeftSemi    JoinKind = "leftsemi"
	JoinRightAnti   JoinKind = "rightanti"
	JoinRightSemi   JoinKind = "rightsemi"
)

// Join combines the rows with the rows of Right.
type Join struct {
	Span
	Kind  JoinKind
	Keys  []JoinKey
	Right *Pipeline
	// FirstMatch: only the first matching right row is used for each left row
	// (SPL join default, max=1).
	FirstMatch bool
}

// JoinKey equates a field of the left rows with a field of the right rows.
type JoinKey struct{ Left, Right string }

// Union adds the rows of every branch to the rows so far (KQL union as a
// step, SPL append).
type Union struct {
	Span
	Branches []*Pipeline
	// SourceColumn names the column that holds the source of each row (KQL
	// union withsource=). AllTables says the branches are every table (union
	// withsource=... *), so Branches is empty.
	SourceColumn string
	AllTables    bool
}

// Lookup enriches rows from a named table. Rows without a match are kept.
type Lookup struct {
	Span
	Table string    // the lookup or table name as written
	Right *Pipeline // set instead of Table when the lookup side is a sub-query
	Keys  []JoinKey // Left: field of the rows, Right: field of the table
	Out   []Col     // fields taken from the table; nil means all of them
	// Cidr: the key match is a CIDR range match (KQL evaluate ipv4_lookup).
	Cidr bool
}

// Extract runs a regular expression over From and puts its capture groups
// into Names, in group order (SPL rex, KQL extract and parse with regex).
// Rows that do not match are kept; their Names stay missing. A name that
// stands more than once (groups of one name in alternatives, as SPL rex
// allows) gets the value of the first of its groups that took part in the
// match: a writer without such groups writes coalesce over them.
type Extract struct {
	Span
	From  Expr
	Regex string
	Names []string
}

// Expand turns a multi-value field into one row per value (mv-expand, mvexpand).
// Fields lists several columns expanded in parallel (Kusto mv-expand a, b);
// Field is the one column of a single expand.
type Expand struct {
	Span
	Field  string
	Fields []string
}

// Sequence matches several event tests in one group (EQL sequence and sample,
// Sigma temporal correlation).
type Sequence struct {
	Span
	Ordered bool     // the steps must happen in this order
	By      []string // fields that all steps share
	MaxSpan *Lit     // nil when the source gives no time bound
	Steps   []SeqStep
	Until   *SeqStep
}

// SeqStep is one event test of a Sequence.
type SeqStep struct {
	Span
	By   []string // this step's own join fields, positionally matched across steps
	Cond Expr
	// Missing: the step matches when no such event exists (EQL ![ ... ]).
	Missing bool
	// Runs: the step must match this many times in a row ("" means once).
	Runs string
}

// Pivot makes one column per value of a split field (SPL timechart and chart,
// Kusto evaluate pivot). Keys are the row grouping, Split the field whose
// values name the columns, Aggs the value aggregates.
type Pivot struct {
	Span
	Keys    []Key
	Split   []Key
	Aggs    []Agg
	Limit   string // the most series kept (SPL limit=); "" when none
	UseNull bool   // null values are a series of their own (SPL usenull)
}

// Totals sums numeric fields across columns (row totals) or across rows
// (column totals), SPL addtotals.
type Totals struct {
	Span
	Row        bool
	Col        bool
	Label      string
	LabelField string
	Fields     []string
}

// Transaction groups events into transactions (SPL transaction): one row per
// transaction, with the fields of its events and duration and eventcount.
type Transaction struct {
	Span
	Start    Expr // startswith condition
	End      Expr // endswith condition
	By       []string
	MaxSpan  *Lit
	MaxPause *Lit
}

// BagUnpack unpacks a dynamic object into columns (Kusto bag_unpack).
type BagUnpack struct {
	Span
	Column string
	Prefix string
}

// MakeSeries makes a series of values per key over a time range (Kusto
// make-series): one row per key with arrays of the values and the time axis.
type MakeSeries struct {
	Span
	Keys       []Key
	TimeColumn string
	From       Expr
	To         Expr
	Step       *Lit
	Aggs       []Agg
	Default    Expr
}

// MvApply applies a sub-pipeline to the items of a value per row (Kusto
// mv-apply). Name is the column the value is bound to, "" when none.
type MvApply struct {
	Span
	Name  string
	Value Expr
	Sub   *Pipeline
}

// TopNested keeps the top rows at each level (Kusto top-nested).
type TopNested struct {
	Span
	Levels []TopLevel
}

// TopLevel is one level of a TopNested.
type TopLevel struct {
	Span
	N          string // "" means all
	Of         []string
	By         []Agg
	WithOthers bool
}

// Map runs a search once for each input row, with $field$ placeholders filled
// from the row (SPL map). Search is the search text as written; Fields are the
// placeholder field names in order; MaxSearches is the limit as written ("" when
// the source sets none).
type MapSearch struct {
	Span
	Search      string
	Fields      []string
	MaxSearches string
}

// AnomalyDetection marks or filters anomalous events (SPL anomalydetection).
// Fields is the field list; By the grouping fields; Method, Threshold and Action
// are the options as written ("" when the source sets none).
type AnomalyDetection struct {
	Span
	Fields    []string
	By        []string
	Method    string
	Threshold string
	Action    string
}

// Transpose turns rows into columns (SPL transpose). Limit is the number of rows
// as written ("" when the source sets none); ColumnName is the first column's
// name; HeaderField is the field giving the column names; IncludeEmpty is the
// option as written ("" when none).
type Transpose struct {
	Span
	Limit        string
	ColumnName   string
	HeaderField  string
	IncludeEmpty string
}

// FillNull fills every field of the result with Value (SPL fillnull without a
// field list).
type FillNull struct {
	Span
	Value Expr
}

// Tstats reads a data model with a filter and an aggregation in one command
// (SPL tstats). Datamodel is the data model name as written; Where is the filter
// (nil when none); Aggs are the aggregates; Keys the grouping fields;
// SummariesOnly and AllowOldSummaries are the options as written.
type Tstats struct {
	Span
	Datamodel         string
	Where             Expr
	Aggs              []Agg
	Keys              []Key
	SummariesOnly     string
	AllowOldSummaries string
}

// TopValues lists the most common values of fields (SPL top with useother). N
// is the limit as written; Fields are the fields counted; By the grouping
// fields; CountField and PercentField name the count and percentage columns;
// ShowCount and ShowPercent say whether they are kept; OtherStr names the row
// of the values beyond the limit.
type TopValues struct {
	Span
	N            string
	Fields       []string
	By           []string
	CountField   string
	PercentField string
	ShowCount    bool
	ShowPercent  bool
	OtherStr     string
}

// Makemv splits a field into a multivalue field with a regular expression
// tokenizer (SPL makemv tokenizer=).
type Makemv struct {
	Span
	Field     string
	Tokenizer string
}

// Bucket puts a field into at most Bins bins (SPL bucket bins=).
type Bucket struct {
	Span
	Field string
	Bins  string
}

// Untable turns columns into rows (SPL untable): Key is the row key, NameColumn
// the column of the other fields' names, ValueColumn the column of their values.
type Untable struct {
	Span
	Key         string
	NameColumn  string
	ValueColumn string
}

// Cluster groups events by similarity (SPL cluster). ShowCount adds the cluster
// size; CountField and LabelField name the two columns; Field is the field
// analyzed ("" for the event text).
type Cluster struct {
	Span
	ShowCount  bool
	CountField string
	LabelField string
	Field      string
}

// Trendline computes moving averages (SPL trendline). Terms are the trends.
type Trendline struct {
	Span
	Terms []TrendTerm
}

// TrendTerm is one moving average: Kind is sma, ema or wma; Period the window;
// Field the input; Name the output ("" when the source names none).
type TrendTerm struct {
	Span
	Kind   string
	Period string
	Field  string
	Name   string
}

// Mstats reads metrics with a filter and an aggregation in one command (SPL
// mstats). Aggs are the aggregates; Where the filter (nil when none); Keys the
// grouping fields; Span the time bucket as written ("" when none).
type Mstats struct {
	Span
	Aggs     []Agg
	Where    Expr
	Keys     []Key
	TimeSpan string
}

// Foreach runs a subsearch for each field of Fields (SPL foreach). Body is the
// subsearch text as written, with <<FIELD>> placeholders.
type Foreach struct {
	Span
	Fields []string
	Body   string
}

// Gentimes generates time ranges (SPL gentimes). Start, End and Increment are
// the arguments as written ("" when none).
type Gentimes struct {
	Span
	Start     string
	End       string
	Increment string
}

// Predict forecasts a time series (SPL predict). Fields are the series; the
// options are as written ("" when none).
type Predict struct {
	Span
	Fields         []string
	FutureTimespan string
	Algorithm      string
	Holdback       string
}

// Kmeans partitions rows into clusters (SPL kmeans). K is the cluster count as
// written; Fields the fields used (nil for all numeric fields).
type Kmeans struct {
	Span
	K      string
	Fields []string
}

// Xyseries turns rows into a table (SPL xyseries): XField is the x-axis label,
// YNameField the column of series names, YDataFields the value columns.
type Xyseries struct {
	Span
	XField      string
	YNameField  string
	YDataFields []string
}

// OutputLookup writes the rows to a lookup file (SPL outputlookup).
type OutputLookup struct {
	Span
	Filename string
}

// OutputCSV writes the rows to a CSV file (SPL outputcsv).
type OutputCSV struct {
	Span
	Filename string
}

// Format puts the rows into one formatted search string (SPL format).
type Format struct {
	Span
	MaxResults string
}

// Opaque is a part of the query kept as text. As a Stage it is a step that no
// rule models; in Query.Blocks it is metadata or a comment; in Source.Origin
// it is the data-source selector.
type Opaque struct {
	Span
	Lang string // language of Text
	Text string // exact text; for a step, without the leading pipe
	// Reason as the reader knows it. A writer may turn NotMapped into
	// NoEquivalent for a construct it declares its language cannot say.
	Reason Reason
	// What names the construct for the scoreboard: a command or operator name
	// ("transaction", "mv-apply"), "fn:<name>", "macro:<name>".
	What string
	// SyntaxFailure is set by a native reader when this exact source part is
	// known to violate its grammar. Opaque coverage gaps keep it false.
	SyntaxFailure bool
	// Carrier is set when the reader decoded this node from a carrier comment
	// that an earlier translation wrote.
	Carrier bool
}

func (*Filter) stage()           {}
func (*Extend) stage()           {}
func (*Project) stage()          {}
func (*Aggregate) stage()        {}
func (*Sort) stage()             {}
func (*Limit) stage()            {}
func (*Unsorted) stage()         {}
func (*Top) stage()              {}
func (*Dedup) stage()            {}
func (*Join) stage()             {}
func (*Union) stage()            {}
func (*Lookup) stage()           {}
func (*Extract) stage()          {}
func (*Expand) stage()           {}
func (*Sequence) stage()         {}
func (*Pivot) stage()            {}
func (*Totals) stage()           {}
func (*Transaction) stage()      {}
func (*BagUnpack) stage()        {}
func (*MakeSeries) stage()       {}
func (*MvApply) stage()          {}
func (*TopNested) stage()        {}
func (*MapSearch) stage()        {}
func (*AnomalyDetection) stage() {}
func (*Transpose) stage()        {}
func (*FillNull) stage()         {}
func (*Tstats) stage()           {}
func (*TopValues) stage()        {}
func (*Makemv) stage()           {}
func (*Bucket) stage()           {}
func (*Untable) stage()          {}
func (*Cluster) stage()          {}
func (*Trendline) stage()        {}
func (*Mstats) stage()           {}
func (*Foreach) stage()          {}
func (*Gentimes) stage()         {}
func (*Predict) stage()          {}
func (*Kmeans) stage()           {}
func (*Xyseries) stage()         {}
func (*OutputLookup) stage()     {}
func (*OutputCSV) stage()        {}
func (*Format) stage()           {}
func (*Opaque) stage()           {}

// Groups returns the stages of one pipeline grouped by source step: stages
// that follow each other and share a non-empty Span came from one step.
func Groups(stages []Stage) [][]Stage {
	var out [][]Stage
	for _, st := range stages {
		if n := len(out); n > 0 {
			last := out[n-1][0].Pos()
			if !last.Empty() && last == st.Pos() {
				out[n-1] = append(out[n-1], st)
				continue
			}
		}
		out = append(out, []Stage{st})
	}
	return out
}
