package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

type EnterpriseVerifier struct {
	Client   *http.Client
	Project  string
	SiteKey  string
	endpoint string
}

func (v EnterpriseVerifier) Assess(ctx context.Context, token string) (Assessment, error) {
	base := v.endpoint
	if base == "" {
		base = "https://recaptchaenterprise.googleapis.com"
	}
	var response struct {
		TokenProperties *struct {
			Valid      bool      `json:"valid"`
			Hostname   string    `json:"hostname"`
			Action     string    `json:"action"`
			CreateTime time.Time `json:"createTime"`
		} `json:"tokenProperties"`
		RiskAnalysis *struct {
			Score *float64 `json:"score"`
		} `json:"riskAnalysis"`
	}
	payload := map[string]any{"event": map[string]string{"token": token, "siteKey": v.SiteKey, "expectedAction": "report_query"}}
	if err := postJSON(ctx, v.Client, base+"/v1/projects/"+v.Project+"/assessments", payload, &response); err != nil {
		return Assessment{}, err
	}
	if response.TokenProperties == nil || response.RiskAnalysis == nil || response.RiskAnalysis.Score == nil {
		return Assessment{}, errors.New("invalid bot assessment")
	}
	t := response.TokenProperties
	return Assessment{Valid: t.Valid, Score: *response.RiskAnalysis.Score, Action: t.Action, Hostname: t.Hostname, Created: t.CreateTime}, nil
}

type CloudLogWriter struct {
	Client          *http.Client
	Project         string
	Bucket          string
	endpoint        string
	storageEndpoint string
}

// The full, consented report is stored separately so a parser-sized query never
// exceeds Cloud Logging's entry limit. Only server-generated IDs name objects.
func (w CloudLogWriter) Write(ctx context.Context, report StoredReport) error {
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(report.ID) {
		return errors.New("invalid report identity")
	}
	object := "reports/v1/" + report.ID + ".json"
	storage := w.storageEndpoint
	if storage == "" {
		storage = "https://storage.googleapis.com"
	}
	params := url.Values{"uploadType": {"media"}, "name": {object}, "ifGenerationMatch": {"0"}}
	var response struct{}
	if err := postJSON(ctx, w.Client, storage+"/upload/storage/v1/b/"+url.PathEscape(w.Bucket)+"/o?"+params.Encode(), report, &response); err != nil {
		return err
	}
	base := w.endpoint
	if base == "" {
		base = "https://logging.googleapis.com"
	}
	metadata := map[string]any{
		"id": report.ID, "requestId": report.RequestID, "fingerprint": report.Fingerprint,
		"receivedAt": report.ReceivedAt, "source": report.Source, "target": report.Target,
		"status": report.Status, "versions": report.Versions,
		"reportObject": "gs://" + w.Bucket + "/" + object,
	}
	payload := map[string]any{
		"logName":  "projects/" + w.Project + "/logs/query-converter-reports",
		"resource": map[string]any{"type": "global", "labels": map[string]string{"project_id": w.Project}},
		"entries":  []any{map[string]any{"insertId": report.Fingerprint, "timestamp": report.ReceivedAt, "severity": "NOTICE", "jsonPayload": metadata}},
	}
	return postJSON(ctx, w.Client, base+"/v2/entries:write", payload, &response)
}

// Errors are deliberately constant: GCP error bodies and request payloads must
// never appear in application logs or responses. There are no automatic retries.
func postJSON(ctx context.Context, client *http.Client, endpoint string, payload, response any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("request encoding failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("request creation failed")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return errors.New("cloud service unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("cloud service rejected request")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(data) > 65536 {
		return errors.New("invalid cloud response")
	}
	if json.Unmarshal(data, response) != nil {
		return errors.New("invalid cloud response")
	}
	return nil
}
