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
func TestStructuredLoggingUsesPrivateLogAndNoURLPayload(t *testing.T) {
	var stored map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v2/entries:write" || r.URL.RawQuery != "" {
			t.Error("unexpected log endpoint")
		}
		if err := json.NewDecoder(r.Body).Decode(&stored); err != nil {
			t.Error(err)
		}
		w.WriteHeader(200)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	writer := CloudLogWriter{Client: server.Client(), Project: "test-project", endpoint: server.URL}
	report := StoredReport{Report: validReport(), ID: "server-id", Fingerprint: "stable-fingerprint", ReceivedAt: time.Now().UTC()}
	if err := writer.Write(context.Background(), report); err != nil {
		t.Fatal(err)
	}
	if stored["logName"] != "projects/test-project/logs/query-converter-reports" {
		t.Fatal(stored["logName"])
	}
	entry := stored["entries"].([]any)[0].(map[string]any)
	if entry["insertId"] != "stable-fingerprint" {
		t.Fatal(entry)
	}
	payload := entry["jsonPayload"].(map[string]any)
	if payload["query"] != report.Query || payload["id"] != "server-id" || payload["requestId"] != report.RequestID {
		t.Fatal("structured report missing")
	}
	if _, ok := entry["httpRequest"]; ok {
		t.Fatal("payload copied to access log")
	}
}
