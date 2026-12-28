# Language packages

Each query language is one package, `engine/lang/<name>`, with two functions:

```go
func Read(text string) *plan.Query      // text of this language → plan
func Write(q *plan.Query) plan.Result   // plan from any language → text of this language
```

`translate.Translate(source, target, query, …)` is `Write(target, Read(source, query))` plus a
self-check. Translation between any two languages works because every reader produces the same
plan for the same meaning and every writer accepts every plan.

The Go files are the reference for the model: `engine/plan/plan.go` (steps), `expr.go`
(expressions), `truth.go` (missing values), `funcs.go` (canonical function names), `dump.go`
(the text form used in tests), `account.go` (accounting), `engine/carry/carry.go` (parts kept as
text), `engine/emit` (writer skeletons).

The one rule above all others: **nothing is dropped and nothing is guessed.** A part that is not
fully understood is kept as text in an `Opaque` node. A wrong native translation is worse than a
carried part.

## Reader

**R1. Total.** `Read` returns a plan for every input. Never nil, no error value. `Query.Lang` is
the language constant, `Query.Text` is the input unchanged, `Root` and `Root.Source` are never
nil. Text from which nothing can be read gives `Source{Kind: SourceNone}` and one
`Opaque{Reason: Unreadable}` stage that spans the whole text.

**R2. Spans.** Every node made from text carries its `Span` (byte offsets into `Query.Text`,
half-open). A node the reader makes up while rewriting has the zero span and lives inside a
stage that has a real one.

**R3. Accounting.** The units of a query are: every comment or metadata block
(`Query.Blocks`), every `let` (`Query.Lets`), the data source (`Root.Source`), every top-level
step (`Root.Stages`). `plan.Coverage(q)` must return nil: every byte outside the unit spans is
white space or a step separator. A step's span runs from its first token to its last token: it
excludes the leading pipe and a comment after its last token, and includes anything between its
tokens. When one source step reads into several stages, give all of them the same span (see
`plan.Groups`); a writer then writes all of them or carries the step once.

**R4. Draft.** Set `Query.Draft` only when the text cannot be finished: it ends inside a string,
a quoted name, a block comment or an open bracket, or its last step ends with a pipe, a comma, a
binary operator or a keyword that still needs its operand. The rest of the plan may then be
empty. Text that is wrong in the middle is not a draft: read what can be read and keep the rest
as `Unreadable`.

**R5. Comments and carriers.** Every comment of the source becomes a block, also a comment
between the tokens of a step, so that it survives when the step is written natively.

- Line comments (`//`, `#`): hand each run of consecutive comment lines to `carry.Lines` (the
  text after the marker, one entry per line). Block comments (SPL triple backticks): hand the
  content to `carry.Block`.
- An item with `Header` set is the header of an earlier partial translation: append its span to
  `Query.Skipped` and make no node.
- Otherwise set `Item.Node.Span` (first marker to the end of the last line, without the line
  break) and place the node: a decoded carrier (`Node.Carrier`) that stands after the data
  source and whose reason is not `source`, `metadata` or `comment` is a **step**, appended to
  `Root.Stages` at its position. Everything else (plain comments anywhere, carriers with reason
  `source` or `metadata`, any carrier before the data source) goes to `Query.Blocks` in source
  order.
- Text that is not part of the query and that the language has no comment syntax for (a title
  or description around a KQL query, a `/* … */` block, a `#`, `//` or `--` line in SPL) is a
  block with reason `Comment` and `What` `prose`, and one note in `Query.Notes` with the code
  `not-query-text` says that it was kept as a comment. Use it only for text that stands apart
  from the steps: whole lines before the first step, after the last one or between two steps.
  Text inside a step that cannot be read stays `Unreadable`.
- A further query in the same text (KQL: after a blank line, a line that starts a new query) is
  one block with reason `NotMapped` and `What` `plan.WhatStatement` that holds the rest of the
  text. The driver translates it as a query of its own and puts the result after this one.

**R6. Kept text.** Use the smallest unit that is safe.

- A function the model has no canonical name for: `Call{Native: name, Lang: lang}` (see R8).
  The step stays structured.
- An expression that cannot be parsed inside a step that can: `OpaqueExpr`.
- A step: an `*Opaque` stage. `Text` is the exact text of the step without its leading pipe.
- Reasons: `Unreadable` (the syntax was not understood), `NotMapped` (understood, but the model
  has no node for it), `External` (it needs a definition that is not in the query: a macro, a
  saved function), `Display` (it only changes presentation: KQL `render`), `NoEffect` (it
  changes nothing by its usual definition: an empty tuning macro).
- An assumption about text whose meaning the query does not settle (a well-known macro read by
  its usual definition) is recorded in `Query.Notes` with the code `assumed-definition`.
- `What` names the construct for the scoreboard, lower case and without arguments: the command
  or operator name (`transaction`, `mv-apply`, `evaluate`), `fn:<name>`, `macro:<name>`.

**R7. Meaning.** Tests in the plan are two-valued (package comment of `plan`): on a missing or
null operand every positive test is false, `Not` is plain negation, `Not{Strict: true}` is true
only when every field read is present and the test is false. Turn the language's own rules for
missing values into that form with `plan.Truth` (`Known`, `Strict`, `TNot`, `TAnd`, `TOr`) and
store `Truth.T`. Pass every filter condition through `plan.Simplify`. Case sensitivity is
explicit: set `CI` exactly where the language ignores case. The first tier's files are the
reference for each language's rules (`engine/null_semantics.go`, `predicates.go`, `emit.go`,
`filter_types.go`, `scalar.go`): the plan of a query must mean what the first tier takes it to
mean.

**R7a. Order of rows.** The order of rows means the same in every plan: a `Sort` or a `Top`
states it, the items of an `Expand` and the matches of a `Sequence` come in an order of their
own, a per-group `Aggregate` ends it, and every other step keeps it. An order that the query
does not state is not part of what it asks for, so state the order of your language only where
a step reads it (a limit, a dedup, a running value, a first match): Splunk's search order
before `head`. Where your language ends an order that the plan would keep (Kusto behind
`join`, `mv-expand` and `union`), put a `plan.Unsorted` step there. No writer gets that step:
a text that keeps the order is one of the answers (`plan.OrderKept`). A note in `Query.Notes`
says what was assumed about the step at its span; the driver leaves it out where the target
keeps that step as text.

**R8. Canonical names.** Map a native function to a name of `funcs.go` only when its meaning
matches the comment there exactly, including argument order (reorder the arguments to the
canonical order) and index base (convert a literal index; otherwise keep the native call). Tests
are not calls: `startswith`, `like`, `match`, `cidrmatch`, `isnull`, `in` read into `Match`,
`Cmp`, `In`, `IsNull`, `IsEmpty`. A `Field` is one exact column name, without the source's quoting;
dots inside that name are literal. A member or position access is `Index` with its base and one
key. KQL dot access and bracket access both read as `Index`, including when the base is a `Field`;
a quoted dotted column name remains one `Field`. An index with a non-literal key is also `Index`.

**R8a. Placeholders.** A reader reads the placeholders the writers put where the source names
no data (W7) as "nothing stated": KQL `Source` and `Source_<n>`, SPL `index=YOUR_INDEX` and
`index=YOUR_INDEX_<n>`, EQL `any`, Sigma `logsource: {}` all give `SourceNone`, and the Sigma
title `Converted query` goes to `Query.Skipped`.

**R9. Names of results.** A step that creates a field without naming it (KQL `summarize count()`
gives `count_`, SPL `stats count` gives `count`) records the name the language gives it, so that
later steps and other languages refer to the same field.

**R10. Same meaning, same plan.** Two queries that mean the same in two languages must dump to
the same plan. The forms every reader uses:

| Meaning | Plan |
|---|---|
| A field compared with a literal | `Cmp` with the field on the left. `5 < x` reads as `Cmp{Gt, x, 5}`. |
| Not equal | `Not(Cmp{Eq})`, plain or strict by the language's rule for a missing field (R7). |
| A wildcard pattern with no wildcard in it | `Cmp{Eq}`. |
| A pattern whose only wildcards are one leading and/or one trailing "any characters" | `Match{Contains}`, `Match{Prefix}` or `Match{Suffix}` with the text between them. |
| Any other wildcard pattern | `Match{Glob}` with the decoded tokens. |
| A field tested against a lone "any characters" wildcard (`field=*`) | `Not(IsNull(field))`. |
| Has a value / has no value | `Not(IsNull(x))` / `IsNull(x)`. "Missing or empty text" is `IsEmpty(x)`; `plan.Simplify` turns `(or (isnull x) (eq x ""))` and `(not! (eq x ""))` into it. In a language whose text values are never missing but empty (KQL), a comparison with `""` reads as `IsEmpty`. |
| A list of values | `In`, with `CI` when the language compares them ignoring case. An `or` of tests stays an `Or`. A list with wildcard values reads as an `Or` of the tests above. |
| A range `a .. b` | `And(Cmp{Ge}, Cmp{Le})`. |
| A regular expression | `Match{Regex}` with the pattern as written, `Flavor` the language, `Full` when the language anchors it to the whole value. |
| A free-text term (no field) | `Match` on `AnyField`: `Term` where the language matches whole terms (SPL bare terms, KQL `search`/`has`), `Contains` where it matches substrings (Sigma keywords). |
| An escaped character in a value | The decoded character. Writers quote again for their language. |
| `ago(1d)`, `now()` | `Call{FnAgo, Lit{Duration, "1d"}}`, `Call{FnNow}`. A relative-time string (SPL `earliest=-24h`) reads the same way. |
| The event's time: used without naming a field (SPL `earliest=`, `timechart`; LEQL `timeslice`; FQL `timerange`; Sigma `timeframe`) or by the language's own name for it (SPL `_time`, EQL `@timestamp`, KQL `TimeGenerated` and `Timestamp`) | `EventTime` where it is read and the name `plan.TimeName` where it is named (an assigned field, a column, a group key, an aggregate's output, a join key), before and after an assignment alike. `plan.Finish`, the last call of every `Read`, does this from the language's names and keeps the name the query used in `Query.TimeField`. A time window is `Cmp{Ge, EventTime, Call{FnAgo, …}}`; a time bucket is `Call{FnBin, EventTime, Lit{Duration}}` as an aggregation key. |
| Sort | Every key carries its direction explicitly, also when the language's default applies, and the place of rows without the key: as written, else the language's default when it defines one (KQL: first when ascending, last when descending; SPL and EQL: last). |
| Sort and keep the first N in one step (KQL `top`, SPL `sort N`) | `Top`. SPL `sort` without a count keeps 10000 rows: `Top` with `N` 10000. `sort 0` is a `Sort`. |
| Any other step with an implicit row limit | The step and a `Limit` with the same span. |

**R10a. One last step.** `Read` ends with `return plan.Finish(q, <event-time names>)`. Besides the
event time it puts a computed field that the next aggregation groups by into that aggregation's
key (`extend d = bin(t, 1h) | summarize by d` and `summarize by d = bin(t, 1h)` are one plan) and
clears marks that change nothing.

**R11. Speed.** Reading is linear in practice. The corpus check fails on a read over one second.

## Writer

**W1. Skeleton.** KQL and SPL build on `emit.WritePipe`; Sigma, EQL, LEQL and FQL on
`emit.WriteShape`. The skeleton owns carrying, comment placement, data-source placeholders and
let inlining. The language supplies how a source, a step and an expression are spelled.

**W2. Nothing dropped.** For anything the language cannot say, or has no rule for yet, return
`emit.No(reason, what)`: `plan.NoEquivalent` when the language cannot say it, `plan.NotMapped`
when only the rule is missing. Never write a weaker or a stronger form without a note, never
skip an argument, an option or a stage.

**W3. Same truth table.** Write each test so that it is true for exactly the rows the plan says,
including rows where a field is missing. Use `plan.NNF` and the language's own forms for plain
and strict negation. Where the language has no exact form, write the closest one and record
`w.Note(span, "missing-values", …)`; other differences use the codes listed in
`plan/result.go`. A note states the difference in one plain sentence. A time window may be
written with the boundary instant included or excluded (`> ago(1d)` as `earliest=-1d`).

**W4. One spelling.** The writer is a formatter with one fixed output for a plan, so that
`Write(Read(Write(q).Text)).Text == Write(q).Text`. Shapes:

| Language | Shape |
|---|---|
| KQL | `let` statements, one per line, each ending in `;`. The data source on its own line, then one step per line starting with `\| `. |
| SPL | `search index=YOUR_INDEX` plus the first filter's terms when all of them are search terms, then one step per line starting with `\| `. Commands and functions lower case; `AND`, `OR`, `NOT`, `AS`, `BY` upper case. |
| EQL | The event query on one line (`any where …`, or `<category> where …` when the condition starts with that test), each pipe on its own line. A sequence has one line per step. |
| LEQL | One line: `where(…) groupby(…) calculate(…) sort(…) limit(…)`, each clause only when needed. |
| FQL | One line. |
| Sigma | YAML with the keys in this order: `title`, the other metadata keys, `logsource`, `detection` (selections, then `condition`), `fields`, `x-untranslated`. |

Prefer the idiomatic spelling (SPL `Cmd="*mimi*"`, KQL `contains`, Sigma `|contains`) over a
regular expression whenever it has the same truth table, case behaviour included.

A step that came from one source step may be written as several lines: return them joined by a
line break and `| `.

**W5. Exact quoting.** A value may contain the language's own syntax characters: quotes,
backslashes, wildcards, pipes, line breaks, comment markers. Quote so that the reader gets the
same value back; when the language cannot spell a value, return `emit.No`.

**W6. Own text comes back.** An `Opaque` step, a source `Origin`, a `Call{Native}` or an
`OpaqueExpr` whose `Lang` is this language is written back as its text (the skeleton does this
for steps and sources). Rule metadata of this language goes back to its place.

**W6a. The event's time.** `EventTime` and the name `plan.TimeName` are spelled alike: as the
language's own field for the time of the event (SPL `_time`, EQL `@timestamp`). Where the schema
decides the name (KQL), the name the query's own text uses, else the usual one with the note
`assumed-definition`. A language without such a field (LEQL, Sigma, FQL) writes the source's name
for it, `Query.TimeField`, as it writes every other field name unchanged; when that is empty it
refuses (or uses a documented default with the note `assumed-definition`).

**W6b. The searched time range.** EQL, LEQL and Sigma take the time range of a search beside
the query (`plan.TimeBeside`). For them the skeleton takes a test that only limits the time of
the event by a value that is the same for every row (`plan.TimeBound`) out of a filter and
carries it with the reason `time-range` and the test's own text, where the range of the search
means the same: the test is joined to the rest of its filter by `and`, it keeps the same rows
before every earlier step, and its text has a place of its own. The writer of such a language
never sees these tests; one that stays (after an aggregation, on a join side) is refused like
any other. The result has the note `time-range` and is not partial for it. When such a part is
translated on, the driver reads it again in its own language and a target that has words for a
time range writes it natively, at the start of the query.

**W6c. A step that is not written is lost.** The reason a step is carried with is never weaker
than what happened: a step that holds a display-only part beside other stages, or inside a join
side, is carried as not translated. A display-only step inside a nested pipeline is carried
beside the step that holds the pipeline, which is written without it. A result without any
text is partial, whatever its parts say.

**W7. Data sources.** A source from another language becomes the placeholder of this language
and the skeleton carries the original: KQL `Source` (`Source_1`, `Source_2` … when the query has
several), SPL `index=YOUR_INDEX` (`index=YOUR_INDEX_1` …), EQL `any`, Sigma `logsource: {}`.
A source that names no data (`SourceNone`) gets the same placeholder without a carried note.
LEQL and FQL have no data source in the query text. A pipeline language spells its placeholder
in `Dialect.Placeholder` and writes a foreign source with `Writer.Placeholders`; the skeleton
names the placeholder in the carried note when there are several.
When the target is the language a carried source was written in, the driver puts it back in
place of the placeholder: only when the query reads one placeholder and nothing else, and one
source is carried without the name of a placeholder.

## Tests

Expectations come first and from the vendor's documentation and the model's definition, never
from the code's output.

```go
func TestRead(t *testing.T)       { langtest.Reads(t, "testdata/read.txt", Read) }
func TestCorpus(t *testing.T)     { langtest.Corpus(t, plan.KQL, Read) }
func TestFixedPoint(t *testing.T) { langtest.FixedPoint(t, plan.KQL, Read, Write) }
```

`testdata/read.txt` holds cases of a query and the `plan.Dump` it must read to:

```
@@ case: equality and a substring test
T | where User == "admin" and Cmd contains "mimi"
@@ plan
kql
source named [T] origin source kql "T"
filter (and (eq $User "admin") (contains~ $Cmd "mimi"))
```

`langtest.Corpus` runs the reader on the real queries of the language (a local, untracked
corpus): accounting must hold on every query, and the log ranks what is not read yet.
`langtest.FixedPoint` runs the writer on those readings: the written text must be complete, read
back to the same plan and write to the same text.

Run from `engine/` with `GOWORK=off`.
