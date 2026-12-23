package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEnterpriseAssessmentVerifiesServerRequestAndResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/projects/test-project/assessments" || r.URL.RawQuery != "" {
			t.Error("unexpected assessment URL")
		}
		var body struct {
			Event map[string]string `json:"event"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("bad assessment body")
		}
		if body.Event["token"] != "token" || body.Event["siteKey"] != "site-key" || body.Event["expectedAction"] != "report_query" || len(body.Event) != 3 {
			t.Error("assessment event does not match contract")
		}
		fmt.Fprintf(w, `{"tokenProperties":{"valid":true,"hostname":"craftedsignal.github.io","action":"report_query","createTime":%q},"riskAnalysis":{"score":0.9},"futureField":true}`, time.Now().UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	bot := EnterpriseVerifier{Client: server.Client(), Project: "test-project", SiteKey: "site-key", endpoint: server.URL}
	a, err := bot.Assess(context.Background(), "token")
	if err != nil || !a.Valid || a.Score != .9 || a.Created.IsZero() {
		t.Fatalf("assessment %+v %v", a, err)
	}
}
func TestEnterpriseMalformedOrUnavailableFailsClosed(t *testing.T) {
	for _, body := range []string{`{}`, `{"tokenProperties":{"valid":true}}`, `{"riskAnalysis":{"score":0.9}}`, `not json`, strings.Repeat("x", 65537)} {
		t.Run(fmt.Sprint(len(body)), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
			defer server.Close()
			bot := EnterpriseVerifier{Client: server.Client(), Project: "test-project", SiteKey: "key", endpoint: server.URL}
			if _, err := bot.Assess(context.Background(), "token"); err == nil {
				t.Fatal("malformed bot response accepted")
			}
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503); fmt.Fprint(w, "sensitive error") }))
	defer server.Close()
	bot := EnterpriseVerifier{Client: server.Client(), Project: "test-project", SiteKey: "key", endpoint: server.URL}
	if _, err := bot.Assess(context.Background(), "token"); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("remote error accepted or reflected")
	}
}
func TestReportObjectIsCreatedBeforeMetadataLog(t *testing.T) {
	var stored map[string]any
	var object StoredReport
	var calls []string
	report := StoredReport{Report: validReport(), ID: strings.Repeat("a", 32), Fingerprint: "stable-fingerprint", ReceivedAt: time.Now().UTC()}
	report.Query = strings.Repeat("<é", 200_000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		if r.Method != "POST" {
			t.Error("unexpected method")
		}
		switch r.URL.Path {
		case "/upload/storage/v1/b/test-project-reports/o":
			if r.URL.Query().Get("uploadType") != "media" || r.URL.Query().Get("ifGenerationMatch") != "0" || r.URL.Query().Get("name") != "reports/v1/"+report.ID+".json" || len(r.URL.Query()) != 3 {
				t.Error("object creation must use server ID and create-only generation precondition")
			}
			if err := json.NewDecoder(r.Body).Decode(&object); err != nil {
				t.Error(err)
			}
		case "/v2/entries:write":
			if len(calls) != 2 || object.Query != report.Query {
				t.Error("log preceded complete object storage")
			}
			if err := json.NewDecoder(r.Body).Decode(&stored); err != nil {
				t.Error(err)
			}
		default:
			t.Error("unexpected endpoint")
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	writer := CloudLogWriter{Client: server.Client(), Project: "test-project", Bucket: "test-project-reports", endpoint: server.URL, storageEndpoint: server.URL}
	if err := writer.Write(context.Background(), report); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || object.Query != report.Query || object.RequestID != report.RequestID {
		t.Fatal("full report object was not stored exactly")
	}
	if stored["logName"] != "projects/test-project/logs/query-converter-reports" {
		t.Fatal("wrong log")
	}
	entry := stored["entries"].([]any)[0].(map[string]any)
	payload := entry["jsonPayload"].(map[string]any)
	if payload["reportObject"] != "gs://test-project-reports/reports/v1/"+report.ID+".json" || payload["id"] != report.ID || payload["requestId"] != report.RequestID || payload["source"] != report.Source {
		t.Fatal("metadata missing")
	}
	for _, key := range []string{"query", "diagnostics", "httpRequest"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("raw report entered log: %s", key)
		}
	}
	body, _ := json.Marshal(stored)
	if len(body) > 4096 || strings.Contains(string(body), report.Query[:50]) {
		t.Fatal("metadata log carries raw content")
	}
}

func TestReportStorageFailuresDoNotLeakOrContinue(t *testing.T) {
	for _, stage := range []string{"object", "metadata"} {
		t.Run(stage, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if stage == "object" || calls == 2 {
					w.WriteHeader(503)
					fmt.Fprint(w, "sensitive error and token")
					return
				}
				fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			writer := CloudLogWriter{Client: server.Client(), Project: "test-project", Bucket: "test-project-reports", endpoint: server.URL, storageEndpoint: server.URL}
			err := writer.Write(context.Background(), StoredReport{Report: validReport(), ID: strings.Repeat("b", 32)})
			if err == nil || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "token") {
				t.Fatal("failure accepted or reflected")
			}
			expected := 1
			if stage == "metadata" {
				expected = 2
			}
			if calls != expected {
				t.Fatal("unexpected retry or log after storage failure")
			}
		})
	}
}

func TestReportObjectNameRejectsUntrustedIdentity(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; fmt.Fprint(w, `{}`) }))
	defer server.Close()
	writer := CloudLogWriter{Client: server.Client(), Project: "test-project", Bucket: "test-project-reports", endpoint: server.URL, storageEndpoint: server.URL}
	for _, id := range []string{"", "../query", "a?query=secret", strings.Repeat("a", 33)} {
		if writer.Write(context.Background(), StoredReport{ID: id}) == nil {
			t.Fatal("untrusted object name accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid identity reached cloud")
	}
}
