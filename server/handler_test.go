package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	converter "github.com/craftedsignal/query-converter/engine"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordingWriter struct {
	mu      sync.Mutex
	reports []StoredReport
	err     error
}

func (w *recordingWriter) Write(_ context.Context, r StoredReport) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.reports = append(w.reports, r)
	return nil
}

type fixedBot struct {
	assessment Assessment
	err        error
	calls      int
}

func (b *fixedBot) Assess(_ context.Context, _ string) (Assessment, error) {
	b.calls++
	return b.assessment, b.err
}
func validReport() Report {
	return Report{SchemaVersion: 1, Source: "kql", Target: "spl", Query: `SecurityEvent | where EventID == 4624 | take 1`, Status: "unsupported", Diagnostics: []Diagnostic{{Severity: "error", Code: "unsupported", Message: "This filter cannot be translated"}}, Versions: map[string]string{"kql": "v1.0.0"}, Consent: true, Completed: true, RequestID: "3a6ef38e-7668-4510-aadf-a77663d90bdb"}
}
func fixture(t *testing.T) (*Handler, *recordingWriter, *fixedBot) {
	t.Helper()
	w := &recordingWriter{}
	bot := &fixedBot{assessment: Assessment{Valid: true, Score: 0.9, Action: "report_query", Hostname: "convert.craftedsignal.io", Created: time.Now()}}
	h, err := NewHandler(Config{Origins: []string{"https://convert.craftedsignal.io"}, ReportHost: "query-reports.craftedsignal.io", MinimumScore: 0.5, MaxPerMinute: 100, MaxCacheEntries: 16}, bot, w)
	if err != nil {
		t.Fatal(err)
	}
	return h, w, bot
}
func request(h http.Handler, body any) *httptest.ResponseRecorder {
	var payload []byte
	if raw, ok := body.(string); ok {
		payload = []byte(raw)
	} else {
		payload, _ = json.Marshal(body)
	}
	req := httptest.NewRequest("POST", "https://query-reports.craftedsignal.io/v1/reports", bytes.NewReader(payload))
	req.Header.Set("Origin", "https://convert.craftedsignal.io")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bot-Token", "opaque-score-token")
	addCSRF(req)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	return res
}

func TestAcceptedReportStoresOnlyServerOwnedIdentity(t *testing.T) {
	h, w, _ := fixture(t)
	r := validReport()
	res := request(h, r)
	if res.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", res.Code, res.Body)
	}
	if len(w.reports) != 1 {
		t.Fatal("report not stored")
	}
	stored := w.reports[0]
	if stored.ID == "" || stored.Fingerprint == "" || stored.ReceivedAt.IsZero() || stored.ID == r.RequestID {
		t.Fatal("identity was not assigned by server")
	}
	if strings.Contains(res.Body.String(), r.Query) {
		t.Fatal("query reflected")
	}
	if got := res.Header().Get("Access-Control-Allow-Origin"); got != "https://convert.craftedsignal.io" {
		t.Fatal(got)
	}
}
func TestStrictHTTPBoundary(t *testing.T) {
	cases := []struct {
		name, method, path, origin, contentType, body string
		status                                        int
	}{
		{"get", "GET", "/v1/reports", "https://convert.craftedsignal.io", "application/json", "", 405},
		{"unknown route", "POST", "/other", "https://convert.craftedsignal.io", "application/json", "{}", 404},
		{"url query", "POST", "/v1/reports?query=secret", "https://convert.craftedsignal.io", "application/json", "{}", 400},
		{"foreign origin", "POST", "/v1/reports", "https://evil.example", "application/json", "{}", 403},
		{"origin suffix", "POST", "/v1/reports", "https://convert.craftedsignal.io.evil.example", "application/json", "{}", 403},
		{"origin path", "POST", "/v1/reports", "https://convert.craftedsignal.io/query-converter/", "application/json", "{}", 403},
		{"missing origin", "POST", "/v1/reports", "", "application/json", "{}", 403},
		{"wrong media", "POST", "/v1/reports", "https://convert.craftedsignal.io", "text/plain", "{}", 415},
		{"unknown property", "POST", "/v1/reports", "https://convert.craftedsignal.io", "application/json", `{"unexpected":true}`, 400},
		{"duplicate property", "POST", "/v1/reports", "https://convert.craftedsignal.io", "application/json", `{"schemaVersion":1,"schemaVersion":1}`, 400},
		{"trailing json", "POST", "/v1/reports", "https://convert.craftedsignal.io", "application/json", "{} {}", 400},
		{"huge body", "POST", "/v1/reports", "https://convert.craftedsignal.io", "application/json", strings.Repeat(" ", MaxBodyBytes+1), 413},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, w, bot := fixture(t)
			req := httptest.NewRequest(tc.method, "https://query-reports.craftedsignal.io"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("X-Bot-Token", "token")
			addCSRF(req)
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("got %d expected %d", res.Code, tc.status)
			}
			if len(w.reports) != 0 || bot.calls != 0 {
				t.Fatal("invalid request reached external service")
			}
		})
	}
}
func TestCORSPreflight(t *testing.T) {
	h, _, _ := fixture(t)
	req := httptest.NewRequest("OPTIONS", "https://query-reports.craftedsignal.io/v1/reports", nil)
	req.Header.Set("Origin", "https://convert.craftedsignal.io")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type,x-bot-token,x-csrf-token")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 204 || res.Header().Get("Access-Control-Allow-Headers") != "Content-Type, X-Bot-Token, X-CSRF-Token" {
		t.Fatalf("%d %v", res.Code, res.Header())
	}
}
func TestInvalidReportsStayLocal(t *testing.T) {
	cases := map[string]func(*Report){
		"schema": func(r *Report) { r.SchemaVersion = 2 }, "language": func(r *Report) { r.Source = "sql" }, "status": func(r *Report) { r.Status = "success" }, "consent": func(r *Report) { r.Consent = false }, "completion": func(r *Report) { r.Completed = false }, "blank": func(r *Report) { r.Query = " " }, "query bytes": func(r *Report) { r.Query = strings.Repeat("é", converter.SourceByteLimit(r.Source)/2+1) }, "diagnostics": func(r *Report) { r.Diagnostics = make([]Diagnostic, 17) }, "diagnostic severity": func(r *Report) { r.Diagnostics[0].Severity = "fatal" }, "diagnostic text": func(r *Report) { r.Diagnostics[0].Message = strings.Repeat("x", 1025) }, "diagnostic position": func(r *Report) { r.Diagnostics[0].Line = -1 }, "version keys": func(r *Report) { r.Versions["attacker"] = "v1" }, "version text": func(r *Report) { r.Versions["kql"] = strings.Repeat("x", 129) }, "request id": func(r *Report) { r.RequestID = "\nlog injection" },
		"open quote": func(r *Report) { r.Query = `event.code == "4624` }, "open group": func(r *Report) { r.Query = `(SecurityEvent | where EventID == 4624 | take 1` }, "dangling op": func(r *Report) { r.Query = `SecurityEvent | where EventID == 4624 | take 1 and` }, "dangling pipeline": func(r *Report) { r.Query = `SecurityEvent | where EventID == 4624 | take 1 |` }, "dangling comparison": func(r *Report) { r.Query = `event.code ==` }, "unknown completeness": func(r *Report) { r.Query = `hello unfinished draft` }, "open comment": func(r *Report) { r.Query = `event.code == 1 /* more` },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h, w, bot := fixture(t)
			r := validReport()
			mutate(&r)
			res := request(h, r)
			if res.Code != 400 {
				t.Fatalf("got %d: %s", res.Code, res.Body)
			}
			if len(w.reports) != 0 || bot.calls != 0 {
				t.Fatal("ineligible report left collector")
			}
		})
	}
}
func TestBotAssessmentFailsClosed(t *testing.T) {
	cases := map[string]func(*fixedBot){"unavailable": func(b *fixedBot) { b.err = errors.New("upstream secret query") }, "invalid": func(b *fixedBot) { b.assessment.Valid = false }, "low score": func(b *fixedBot) { b.assessment.Score = .1 }, "wrong action": func(b *fixedBot) { b.assessment.Action = "login" }, "wrong host": func(b *fixedBot) { b.assessment.Hostname = "evil.example" }, "old": func(b *fixedBot) { b.assessment.Created = time.Now().Add(-3 * time.Minute) }, "future": func(b *fixedBot) { b.assessment.Created = time.Now().Add(time.Minute) }}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h, w, b := fixture(t)
			mutate(b)
			res := request(h, validReport())
			if res.Code != 403 {
				t.Fatalf("got %d", res.Code)
			}
			if len(w.reports) != 0 || strings.Contains(res.Body.String(), "secret") {
				t.Fatal("bot failure leaked data")
			}
		})
	}
	h, w, _ := fixture(t)
	req := httptest.NewRequest("POST", "https://query-reports.craftedsignal.io/v1/reports", strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://convert.craftedsignal.io")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 403 || len(w.reports) != 0 {
		t.Fatal("missing bot token accepted")
	}
}
func TestDedupeAndRateMemoryAreBounded(t *testing.T) {
	h, w, _ := fixture(t)
	r := validReport()
	if request(h, r).Code != 202 {
		t.Fatal("first rejected")
	}
	r.RequestID = "e91be826-d5fc-45bd-af02-83ea9f054d80"
	if request(h, r).Code != 202 || len(w.reports) != 1 {
		t.Fatal("duplicate logged")
	}
	for i := 0; i < 80; i++ {
		r.Query = fmt.Sprintf("SecurityEvent | where EventID == %d | take 1", i)
		request(h, r)
	}
	if len(h.recent) > 16 {
		t.Fatalf("unbounded cache: %d", len(h.recent))
	}
	h2, _, _ := fixture(t)
	h2.config.MaxPerMinute = 2
	for i := 0; i < 2; i++ {
		if request(h2, validReport()).Code != 202 {
			t.Fatal("rate rejected too early")
		}
	}
	if request(h2, validReport()).Code != 429 {
		t.Fatal("global bound not enforced")
	}
}
func TestLogFailureDoesNotAcknowledgeOrLeak(t *testing.T) {
	h, w, _ := fixture(t)
	w.err = errors.New("contains raw sensitive query")
	res := request(h, validReport())
	if res.Code != 503 || strings.Contains(res.Body.String(), "sensitive") {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	w.err = nil
	if request(h, validReport()).Code != 202 || len(w.reports) != 1 {
		t.Fatal("failed storage incorrectly deduplicated")
	}
}
func TestUTF8QueryBoundaryAllowsJSONEscapingOverhead(t *testing.T) {
	h, w, _ := fixture(t)
	r := validReport()
	limit := converter.SourceByteLimit(r.Source)
	base := `SecurityEvent | where Field == "x"`
	r.Query = strings.Repeat("\t", limit-len(base)) + base
	if len(r.Query) != limit {
		t.Fatal(len(r.Query))
	}
	if res := request(h, r); res.Code != 202 || len(w.reports) != 1 {
		t.Fatalf("boundary %d: %s", res.Code, res.Body)
	}
}

func TestJSONKeysAreExactAndRequired(t *testing.T) {
	raw, _ := json.Marshal(validReport())
	for _, body := range []string{
		strings.Replace(string(raw), `"schemaVersion"`, `"SchemaVersion"`, 1),
		strings.Replace(string(raw), `"severity"`, `"Severity"`, 1),
		strings.Replace(string(raw), `"message":`, `"message":"first","message":`, 1),
	} {
		h, w, bot := fixture(t)
		if res := request(h, body); res.Code != 400 {
			t.Fatalf("noncanonical JSON accepted: %d", res.Code)
		}
		if len(w.reports) != 0 || bot.calls != 0 {
			t.Fatal("bad schema reached cloud")
		}
	}
}

func TestSelectedSourceLimitIsEnforcedBeforeCloudCalls(t *testing.T) {
	for _, source := range []string{"kql", "spl", "fql", "leql", "eql", "sigma"} {
		t.Run(source, func(t *testing.T) {
			h, w, bot := fixture(t)
			r := validReport()
			r.Source = source
			r.Query = strings.Repeat("x", converter.SourceByteLimit(source)+1)
			if validateReport(r) {
				t.Fatal("selected native byte ceiling ignored")
			}
			if res := request(h, r); res.Code != 400 || len(w.reports) != 0 || bot.calls != 0 {
				t.Fatal("oversized source reached cloud services")
			}
		})
	}
}

func TestEscapedQueryAtByteLimitFitsWireEnvelope(t *testing.T) {
	h, w, _ := fixture(t)
	r := validReport()
	r.Source = "eql"
	base := `any where Field == "x"`
	r.Query = "//" + strings.Repeat("<", MaxQueryBytes-len(base)-3) + "\n" + base
	body, _ := json.Marshal(r)
	if len(body) < 6*MaxQueryBytes-2048 || len(body) > MaxBodyBytes {
		t.Fatal("fixture does not exercise JSON escaping")
	}
	if res := request(h, r); res.Code != 202 || len(w.reports) != 1 {
		t.Fatalf("escaped query rejected: %d", res.Code)
	}
}

func TestQueriesAndUpstreamErrorsNeverEnterProcessLogs(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	defer log.SetOutput(previous)
	h, w, _ := fixture(t)
	r := validReport()
	r.Query = `SecurityEvent | where Field == "sensitive-unique-marker"`
	w.err = errors.New(r.Query)
	if request(h, r).Code != 503 {
		t.Fatal("log failure not rejected")
	}
	r.Consent = false
	if request(h, r).Code != 400 {
		t.Fatal("unconsented report accepted")
	}
	if captured.Len() != 0 {
		t.Fatalf("unexpected process log: %s", captured.String())
	}
}
