package converter

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type corpusCounts struct {
	Cases              int `json:"cases"`
	Translations       int `json:"translations"`
	NativePassthroughs int `json:"native_passthroughs"`
	CapabilityRefusals int `json:"capability_refusals"`
	ProfileRefusals    int `json:"unverified_profile_refusals"`
	ImplementationGaps int `json:"implementation_gaps"`
	SemanticFailures   int `json:"semantic_failures"`
	ExecutionFailures  int `json:"execution_failures"`
	NullDomainCases    int `json:"null_domain_cases"`
	NullAssignments    int `json:"null_domain_assignments"`
}
type corpusFamilyReport struct {
	corpusCounts
	Pairs              map[string]*corpusCounts `json:"source_target_matrix"`
	Variants           map[string]int           `json:"template_variants"`
	Capabilities       map[string]int           `json:"authored_capability_reasons"`
	ProfileRefusals    map[string]int           `json:"authored_profile_refusal_reasons"`
	ProfileAssumptions map[string]int           `json:"unverified_profile_assumptions"`
	NullPolicies       map[string]int           `json:"source_null_policies"`
	AuthoredGaps       map[string]int           `json:"authored_implementation_gaps"`
}
type corpusFailure struct {
	Index, Family       int
	Kind, Source        string
	Target, Query       string
	Expected, Actual    string
	Status, Diagnostics string
}
type corpusReport struct {
	SchemaVersion, Oracle, Scope string
	KnownCoverageLimits          []string
	Seed                         string
	CorpusCases, CasesRequested  int
	ShardIndex, Shards, Workers  int
	Engine, ArtifactSHA256       string
	RuntimeSHA256, BridgeSHA256  string
	ExecutableSHA256, GoVersion  string
	SourceSHA256                 string
	ParserVersions               map[string]string
	StartedAt                    time.Time
	ElapsedSeconds               float64
	CasesPerSecond               float64
	corpusCounts
	Failures              int
	OracleDigestXORSHA256 string
	Families              map[string]*corpusFamilyReport
	FailureSamples        []corpusFailure
}
type corpusResult struct {
	c        corpusCase
	response Response
	kind     string
	err      error
}

func corpusClassify(c corpusCase, r Response) string {
	if c.Gap != "" && c.Want == "" {
		// Missing authored output coverage is an implementation/oracle gap,
		// regardless of the current response. It never blesses a refusal.
		return "implementation_gap"
	}
	if c.Refusal != "" {
		if r.Status == "unsupported" && r.Output == "" && r.Reportable && r.ID == c.Request.ID {
			if c.RefusalKind == "profile" {
				return "unverified_profile_refusal"
			}
			return "capability_refusal"
		}
		return "semantic_failure"
	}
	if r.Status == "unsupported" || r.Status == "incomplete" || r.Status == "error" {
		return "implementation_gap"
	}
	wantStatus := "warning"
	if c.Request.Source == c.Request.Target {
		wantStatus = "success"
	}
	if r.Status != wantStatus || !corpusExpectedOutput(c, r.Output) || r.Reportable || r.ID != c.Request.ID || len(r.Versions) != 6 {
		return "semantic_failure"
	}
	if wantStatus == "success" {
		return "native_passthrough"
	}
	var schema, order bool
	mapping := ""
	for _, d := range r.Diagnostics {
		schema = schema || d.Code == "schema-assumptions"
		order = order || (d.Code == "row-order" && strings.Contains(d.Message, "total order") && strings.Contains(d.Message, "tiebreakers"))
		if d.Code == "data-source-mapping" {
			mapping += d.Message
		}
	}
	if !schema || (c.RowOrder && !order) {
		return "semantic_failure"
	}
	for _, physical := range c.PhysicalSources {
		if !strings.Contains(mapping, strconv.Quote(physical)) {
			return "semantic_failure"
		}
	}
	for _, unused := range c.UnusedPhysicalSources {
		if strings.Contains(mapping, strconv.Quote(unused)) {
			return "semantic_failure"
		}
	}
	return "translation"
}

var corpusNumberToken = regexp.MustCompile(`^[+-]?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func corpusNumericTokens(text string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(text); {
		start := i
		if text[i] == '"' || text[i] == '\'' || text[i] == '`' {
			quote := text[i]
			i++
			for i < len(text) {
				if text[i] == '\\' {
					i += 2
					continue
				}
				if text[i] == quote {
					i++
					break
				}
				i++
			}
			if i > len(text) {
				return "", false
			}
			out.WriteString(text[start:i])
			continue
		}
		if (text[i] >= 'a' && text[i] <= 'z') || (text[i] >= 'A' && text[i] <= 'Z') || text[i] == '_' {
			i++
			for i < len(text) && ((text[i] >= 'a' && text[i] <= 'z') || (text[i] >= 'A' && text[i] <= 'Z') || (text[i] >= '0' && text[i] <= '9') || text[i] == '_' || text[i] == '.') {
				i++
			}
			out.WriteString(text[start:i])
			continue
		}
		if (text[i] >= '0' && text[i] <= '9') || ((text[i] == '-' || text[i] == '+') && i+1 < len(text) && text[i+1] >= '0' && text[i+1] <= '9') {
			if text[i] == '-' || text[i] == '+' {
				i++
			}
			for i < len(text) && text[i] >= '0' && text[i] <= '9' {
				i++
			}
			if i < len(text) && text[i] == '.' {
				i++
				for i < len(text) && text[i] >= '0' && text[i] <= '9' {
					i++
				}
			}
			if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
				i++
				if i < len(text) && (text[i] == '-' || text[i] == '+') {
					i++
				}
				for i < len(text) && text[i] >= '0' && text[i] <= '9' {
					i++
				}
			}
			token := text[start:i]
			if !corpusNumberToken.MatchString(token) || len(token) > 64 {
				return "", false
			}
			if e := strings.IndexAny(token, "eE"); e >= 0 {
				exponent, err := strconv.Atoi(token[e+1:])
				if err != nil || exponent < -1000 || exponent > 1000 {
					return "", false
				}
			}
			// Exact rational arithmetic is a separate mathematical oracle. It
			// admits 110 and 11e1 while never turning a quoted number into one.
			n, ok := new(big.Rat).SetString(token)
			if !ok {
				return "", false
			}
			out.WriteString("#number{" + n.RatString() + "}")
			continue
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String(), true
}

func corpusExpectedOutput(c corpusCase, actual string) bool {
	// Same-language cases promise byte-for-byte preservation, including numeric
	// spelling. Cross-language numeric literals may have equivalent spellings.
	if c.Request.Source == c.Request.Target {
		return actual == c.Want
	}
	if corpusHasVerifiedNullDomain(c) {
		_, err := corpusCheckNullDomain(c, actual)
		return err == nil
	}
	for _, expected := range append([]string{c.Want}, c.Alternatives...) {
		if actual == expected {
			return true
		}
		a, okA := corpusNumericTokens(actual)
		b, okB := corpusNumericTokens(expected)
		if okA && okB && a == b {
			return true
		}
	}
	return false
}

func (s *corpusCounts) add(kind string, verifiedNull bool) {
	s.Cases++
	if verifiedNull {
		s.NullDomainCases++
		s.NullAssignments += 125
	}
	switch kind {
	case "translation":
		s.Translations++
	case "native_passthrough":
		s.NativePassthroughs++
	case "capability_refusal":
		s.CapabilityRefusals++
	case "unverified_profile_refusal":
		s.ProfileRefusals++
	case "implementation_gap":
		s.ImplementationGaps++
	case "execution_failure":
		s.ExecutionFailures++
	default:
		s.SemanticFailures++
	}
}

func corpusEnvInt(t *testing.T, name string, fallback, low, high int) int {
	t.Helper()
	if os.Getenv(name) == "" {
		return fallback
	}
	n, err := strconv.Atoi(os.Getenv(name))
	if err != nil || n < low || n > high {
		t.Fatalf("%s must be an integer in [%d,%d]", name, low, high)
	}
	return n
}

func corpusFileHash(name string) string {
	f, err := os.Open(name)
	if err != nil {
		return "unavailable"
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(h.Sum(nil))
}

// An optional persistent, local Node subprocess exercises the real optimized
// WASM bridge with exactly the same independently authored cases. It performs
// no network or persistence I/O other than reading the explicitly named assets.
func corpusConverter(t *testing.T) (func(Request) (Response, error), string, string) {
	t.Helper()
	wasm := os.Getenv("QUERY_CORPUS_WASM")
	if wasm == "" {
		return func(r Request) (Response, error) { return convertProven(r), nil }, "native", ""
	}
	runtimePath := os.Getenv("QUERY_CORPUS_RUNTIME")
	if runtimePath == "" {
		runtimePath = "../public/wasm_exec.js"
	}
	wasm, _ = filepath.Abs(wasm)
	runtimePath, _ = filepath.Abs(runtimePath)
	cmd := exec.Command("node", "../scripts/corpus-wasm.cjs", wasm, runtimePath)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("WASM corpus subprocess: %v", err)
		}
	})
	reader := bufio.NewReaderSize(stdout, 64*1024)
	var mu sync.Mutex
	first := true
	return func(request Request) (Response, error) {
		mu.Lock()
		defer mu.Unlock()
		bytes, err := json.Marshal(request)
		if err == nil {
			_, err = stdin.Write(append(bytes, '\n'))
		}
		if err != nil {
			return Response{}, err
		}
		type reply struct {
			line []byte
			err  error
		}
		pending := make(chan reply, 1)
		go func() {
			line, err := reader.ReadBytes('\n')
			pending <- reply{line, err}
		}()
		deadline := 15 * time.Second
		if first {
			deadline, first = 60*time.Second, false
		}
		timer := time.NewTimer(deadline)
		defer timer.Stop()
		var received reply
		select {
		case received = <-pending:
		case <-timer.C:
			_ = cmd.Process.Kill()
			return Response{}, fmt.Errorf("local WASM bridge exceeded %s deadline", deadline)
		}
		if received.err != nil {
			return Response{}, received.err
		}
		var response Response
		err = json.Unmarshal(received.line, &response)
		return response, err
	}, "optimized-wasm", corpusFileHash(wasm)
}

func runSemanticCorpus(t *testing.T, count, shards, shard, workers int, seed uint64, reportPath string) corpusReport {
	t.Helper()
	convert, engine, artifact := corpusConverter(t)
	executable, _ := os.Executable()
	report := corpusReport{
		SchemaVersion: "5", Oracle: "authored-finite-query-templates-v5-rich-pipelines",
		Scope: "Finite typed predicates, ordered pipelines, assignments, count/sum defaults, branch-local UNION bags, lexical LET and bounded relational joins. Independent missing/null truth checks cover KQL, SPL WHERE/SEARCH and Sigma negation; legacy EQL/FQL/LEQL scalar-null profiles remain unverified. Not full vendor-language or backend execution coverage.",
		KnownCoverageLimits: []string{
			"Version 5 uses distinct-name KQL LET declarations. Same-scope duplicate scalar/tabular LET names are vendor-invalid source specimens tested separately outside this finite denominator; earlier version 4 LET specimens do not provide valid vendor-translation coverage.",
			"Grouped SPL SEARCH negation sources use nonnegative numeric bounds because the pinned parser rejects the negative-bound form; this source parser boundary is not a target capability refusal.",
			"The independent null oracle exhausts missing, explicit null, below, equal and above states for three authored numeric atoms under grouped negation, only across KQL, SPL WHERE/SEARCH and Sigma.",
			"Legacy EQL/FQL/LEQL scalar-null truth remains an unverified backend-profile assumption; missing null-test syntax is counted as a profile refusal separately from a verified target capability refusal.",
			"Ordered pipeline targets have authored FIRST/LAST null placement. Mixed nullable-key orders over an open schema are profile refusals; temporary rank columns require a closed input schema so unmentioned fields cannot be overwritten.",
			"Rich pipeline templates cover known numeric/string assignment types, count+sum aggregate defaults, streaming UNION bags, linear occurrence-owned LET and bounded disjoint-schema joins. Existing independent row tests substantiate these finite contracts; the corpus is not a backend execution test.",
			"Runtime schema/type profiles, complete vendor languages, arbitrary scalar functions, nonstreaming unbounded branches and unbounded/colliding-schema joins remain outside this finite corpus.",
		},
		Seed: fmt.Sprintf("0x%x", seed), CorpusCases: corpusTotal, CasesRequested: count,
		ShardIndex: shard, Shards: shards, Workers: workers, Engine: engine, ArtifactSHA256: artifact,
		ExecutableSHA256: corpusFileHash(executable), GoVersion: runtime.Version(), StartedAt: time.Now().UTC(),
		SourceSHA256: os.Getenv("QUERY_CORPUS_SOURCE_SHA256"),
		Families:     map[string]*corpusFamilyReport{}, FailureSamples: []corpusFailure{},
	}
	if engine == "optimized-wasm" {
		runtimePath := os.Getenv("QUERY_CORPUS_RUNTIME")
		if runtimePath == "" {
			runtimePath = "../public/wasm_exec.js"
		}
		report.RuntimeSHA256, report.BridgeSHA256 = corpusFileHash(runtimePath), corpusFileHash("../scripts/corpus-wasm.cjs")
	}
	jobs, results := make(chan int, workers*2), make(chan corpusResult, workers*2)
	var done sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		done.Add(1)
		go func() {
			defer done.Done()
			for index := range jobs {
				c := corpusCaseAt(index, seed)
				r, err := convert(c.Request)
				kind := corpusClassify(c, r)
				if err != nil {
					kind = "execution_failure"
				}
				results <- corpusResult{c, r, kind, err}
			}
		}()
	}
	go func() {
		for index := shard; index < count; index += shards {
			jobs <- index
		}
		close(jobs)
		done.Wait()
		close(results)
	}()
	var digest [32]byte
	for result := range results {
		c, r, kind := result.c, result.response, result.kind
		if report.ParserVersions == nil && len(r.Versions) == 6 {
			report.ParserVersions = r.Versions
		}
		verifiedNull := kind == "translation" && corpusHasVerifiedNullDomain(c)
		report.corpusCounts.add(kind, verifiedNull)
		family := corpusFamilies[c.Family]
		if report.Families[family] == nil {
			report.Families[family] = &corpusFamilyReport{Pairs: map[string]*corpusCounts{}, Variants: map[string]int{}, Capabilities: map[string]int{}, ProfileRefusals: map[string]int{}, ProfileAssumptions: map[string]int{}, NullPolicies: map[string]int{}, AuthoredGaps: map[string]int{}}
		}
		f := report.Families[family]
		f.corpusCounts.add(kind, verifiedNull)
		f.Variants[c.Variant]++
		if c.Refusal != "" {
			if c.RefusalKind == "profile" {
				f.ProfileRefusals[c.Refusal]++
			} else {
				f.Capabilities[c.Refusal]++
			}
		}
		if c.NullProfile != "" {
			f.ProfileAssumptions[c.NullProfile]++
		}
		if c.NullDomain != nil {
			f.NullPolicies[c.NullDomain.SourcePolicy]++
		}
		if c.SourcePolicy != "" {
			f.NullPolicies[c.SourcePolicy]++
		}
		if c.Gap != "" {
			f.AuthoredGaps[c.Gap]++
		}
		pair := c.Request.Source + "->" + c.Request.Target
		if f.Pairs[pair] == nil {
			f.Pairs[pair] = &corpusCounts{}
		}
		f.Pairs[pair].add(kind, verifiedNull)
		// Commutative aggregation is independent of worker completion order.
		oracle, _ := json.Marshal([]any{c.Index, c.Request, c.Want, c.Alternatives, c.Refusal, c.RefusalKind, c.RowOrder, c.NullDomain, c.NullProfile, c.SourcePolicy, c.Gap, c.PhysicalSources, c.UnusedPhysicalSources})
		h := sha256.Sum256(oracle)
		for i := range digest {
			digest[i] ^= h[i]
		}
		if kind == "semantic_failure" || kind == "implementation_gap" || kind == "execution_failure" {
			report.Failures++
			keep := len(report.FailureSamples) < 20
			if !keep {
				sort.Slice(report.FailureSamples, func(i, j int) bool { return report.FailureSamples[i].Index < report.FailureSamples[j].Index })
				keep = c.Index < report.FailureSamples[len(report.FailureSamples)-1].Index
				if keep {
					report.FailureSamples = report.FailureSamples[:len(report.FailureSamples)-1]
				}
			}
			if keep {
				diagnostics, _ := json.Marshal(r.Diagnostics)
				if result.err != nil {
					diagnostics = []byte(result.err.Error())
				}
				report.FailureSamples = append(report.FailureSamples, corpusFailure{c.Index, c.Family, kind, c.Request.Source, c.Request.Target, c.Request.Query, c.Want, r.Output, r.Status, string(diagnostics)})
			}
		}
		if report.Cases%10000 == 0 {
			fmt.Fprintf(os.Stderr, "corpus progress engine=%s shard=%d/%d cases=%d failures=%d elapsed=%s\n", engine, shard, shards, report.Cases, report.Failures, time.Since(report.StartedAt).Round(time.Second))
		}
	}
	report.ElapsedSeconds = time.Since(report.StartedAt).Seconds()
	report.CasesPerSecond = float64(report.Cases) / report.ElapsedSeconds
	report.OracleDigestXORSHA256 = hex.EncodeToString(digest[:])
	sort.Slice(report.FailureSamples, func(i, j int) bool { return report.FailureSamples[i].Index < report.FailureSamples[j].Index })
	if reportPath != "" {
		bytes, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(reportPath+".tmp", append(bytes, '\n'), 0600)
		}
		if err == nil {
			err = os.Rename(reportPath+".tmp", reportPath)
		}
		if err != nil {
			t.Fatalf("write corpus report: %v", err)
		}
	}
	t.Logf("corpus engine=%s cases=%d translations=%d native=%d capability-refusals=%d unverified-profile-refusals=%d null-domain-cases=%d null-assignments=%d gaps=%d semantic-failures=%d rate=%.1f/s report=%s", engine, report.Cases, report.Translations, report.NativePassthroughs, report.CapabilityRefusals, report.ProfileRefusals, report.NullDomainCases, report.NullAssignments, report.ImplementationGaps, report.SemanticFailures, report.CasesPerSecond, reportPath)
	for _, failure := range report.FailureSamples {
		t.Errorf("case=%d family=%s kind=%s %s->%s query=%q status=%s output=%q want=%q diagnostics=%s", failure.Index, corpusFamilies[failure.Family], failure.Kind, failure.Source, failure.Target, failure.Query, failure.Status, failure.Actual, failure.Expected, failure.Diagnostics)
	}
	return report
}

func TestSemanticCorpusOracleEquivalenceBoundaries(t *testing.T) {
	c := corpusCase{Request: Request{Source: "eql", Target: "kql"}, Want: "Source | where value == 110"}
	for _, text := range []string{"Source | where value == 110", "Source | where value == 11e1", "Source | where value == 1.10e+2"} {
		if !corpusExpectedOutput(c, text) {
			t.Errorf("equivalent rational numeric spelling rejected: %q", text)
		}
	}
	for _, text := range []string{`Source | where value == "110"`, "Source | where value == 111", "Source | where value >= 110", "Source | where other == 110", "Source | where value == 1e1000000000"} {
		if corpusExpectedOutput(c, text) {
			t.Errorf("changed type, field, operator or value accepted: %q", text)
		}
	}
	c.Request.Source = "kql"
	if corpusExpectedOutput(c, "Source | where value == 11e1") {
		t.Fatal("same-language preservation must remain byte-exact")
	}
	for bits := 0; bits < 8; bits++ {
		a, b, d := bits&1 != 0, bits&2 != 0, bits&4 != 0
		if !(a || (b && d)) != (!a && (!b || !d)) {
			t.Fatalf("independently authored De Morgan dual is false for assignment %03b", bits)
		}
	}
}

func TestSemanticCorpusSmoke(t *testing.T) {
	// 72 specimens in each family: bounded normal-test coverage of all 36
	// language pairs, multiple operators/patterns and ordered stage templates.
	runSemanticCorpus(t, 72*len(corpusFamilies), 1, 0, 4, corpusSeed, "")
}

func TestSemanticCorpusRun(t *testing.T) {
	if os.Getenv("QUERY_CORPUS") != "1" {
		t.Skip("opt in with QUERY_CORPUS=1; see scripts/run-semantic-corpus.py")
	}
	count := corpusEnvInt(t, "QUERY_CORPUS_CASES", corpusTotal, 1, corpusTotal)
	shards := corpusEnvInt(t, "QUERY_CORPUS_SHARDS", 1, 1, corpusTotal)
	shard := corpusEnvInt(t, "QUERY_CORPUS_SHARD", 0, 0, shards-1)
	workers := corpusEnvInt(t, "QUERY_CORPUS_WORKERS", 4, 1, 64)
	seed := corpusSeed
	if os.Getenv("QUERY_CORPUS_SEED") != "" {
		var err error
		seed, err = strconv.ParseUint(os.Getenv("QUERY_CORPUS_SEED"), 0, 64)
		if err != nil {
			t.Fatal("QUERY_CORPUS_SEED must be a uint64 integer")
		}
	}
	report := runSemanticCorpus(t, count, shards, shard, workers, seed, os.Getenv("QUERY_CORPUS_REPORT"))
	wantCount := (count + shards - 1 - shard) / shards
	if report.Cases != wantCount {
		t.Fatalf("executed %d cases, expected exactly %d", report.Cases, wantCount)
	}
}
