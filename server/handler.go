// The collector has no request logger. Only accepted reports reach the private
// log writer; diagnostics, tokens, origins and rejected bodies are never logged.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	converter "github.com/craftedsignal/query-converter/engine"
)

const MaxQueryBytes = converter.MaxSourceBytes

// JSON may encode each byte as a six-byte escape. The query has a separate
// UTF-8 limit, so the wire cap also leaves room for bounded diagnostics.
const MaxBodyBytes = 6*MaxQueryBytes + 64*1024

type Diagnostic struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
}
type Report struct {
	SchemaVersion int               `json:"schemaVersion"`
	Source        string            `json:"source"`
	Target        string            `json:"target"`
	Query         string            `json:"query"`
	Status        string            `json:"status"`
	Diagnostics   []Diagnostic      `json:"diagnostics"`
	Versions      map[string]string `json:"versions"`
	Consent       bool              `json:"consent"`
	Completed     bool              `json:"completed"`
	RequestID     string            `json:"requestId"`
}
type StoredReport struct {
	Report
	ID          string    `json:"id"`
	Fingerprint string    `json:"fingerprint"`
	ReceivedAt  time.Time `json:"receivedAt"`
}
type Assessment struct {
	Valid    bool
	Score    float64
	Action   string
	Hostname string
	Created  time.Time
}
type BotVerifier interface {
	Assess(context.Context, string) (Assessment, error)
}
type ReportWriter interface {
	Write(context.Context, StoredReport) error
}
type Config struct {
	Origins         []string
	ReportHost      string
	MinimumScore    float64
	MaxPerMinute    int
	MaxCacheEntries int
}
type cacheEntry struct {
	at      time.Time
	pending bool
}
type Handler struct {
	config  Config
	origins map[string]string
	bot     BotVerifier
	writer  ReportWriter
	mu      sync.Mutex
	recent  map[string]cacheEntry
	window  time.Time
	count   int
}

func NewHandler(c Config, bot BotVerifier, writer ReportWriter) (*Handler, error) {
	if bot == nil || writer == nil || len(c.Origins) != 1 || !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z]{2,}$`).MatchString(c.ReportHost) || math.IsNaN(c.MinimumScore) || c.MinimumScore < 0.1 || c.MinimumScore > 1 || c.MaxPerMinute < 1 || c.MaxPerMinute > 1000 || c.MaxCacheEntries < 1 || c.MaxCacheEntries > 4096 {
		return nil, errors.New("invalid collector configuration")
	}
	origins := make(map[string]string, len(c.Origins))
	for _, origin := range c.Origins {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Port() != "" || u.Host != strings.ToLower(u.Host) {
			return nil, errors.New("invalid collector origin")
		}
		origins[origin] = u.Hostname()
	}
	return &Handler{config: c, origins: origins, bot: bot, writer: writer, recent: make(map[string]cacheEntry)}, nil
}
func reject(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":"report_unavailable"}`)
}
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Vary", "Origin")
	if r.Host != h.config.ReportHost {
		reject(w, 403)
		return
	}
	if r.URL.Path != "/v1/reports" && r.URL.Path != "/v1/csrf" {
		reject(w, 404)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		reject(w, 400)
		return
	}
	if len(r.Header.Values("Origin")) != 1 {
		reject(w, 403)
		return
	}
	origin := r.Header.Get("Origin")
	host, allowed := h.origins[origin]
	if !allowed {
		reject(w, 403)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	method := http.MethodPost
	if r.URL.Path == "/v1/csrf" {
		method = http.MethodGet
	}
	if r.Method == http.MethodOptions {
		if r.Header.Get("Access-Control-Request-Method") != method {
			reject(w, 405)
			return
		}
		for _, name := range strings.Split(r.Header.Get("Access-Control-Request-Headers"), ",") {
			name = strings.TrimSpace(strings.ToLower(name))
			if name != "" && name != "content-type" && name != "x-bot-token" && name != "x-csrf-token" {
				reject(w, 403)
				return
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", method)
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Bot-Token, X-CSRF-Token")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(204)
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method+", OPTIONS")
		reject(w, 405)
		return
	}
	if !h.rateAllowed(time.Now()) {
		reject(w, 429)
		return
	}
	if method == http.MethodGet {
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			reject(w, 400)
			return
		}
		h.issueCSRF(w)
		return
	}
	if !validCSRF(r) {
		reject(w, 403)
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || (len(params) > 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) {
		reject(w, 415)
		return
	}
	if r.Header.Get("Content-Encoding") != "" {
		reject(w, 415)
		return
	}
	token := r.Header.Get("X-Bot-Token")
	if len(r.Header.Values("X-Bot-Token")) != 1 || strings.TrimSpace(token) == "" || len(token) > 8192 {
		reject(w, 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			reject(w, 413)
		} else {
			reject(w, 400)
		}
		return
	}
	var report Report
	if !utf8.Valid(body) || !uniqueJSON(body) || !exactSchema(body) {
		reject(w, 400)
		return
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if d.Decode(&report) != nil || !validateReport(report) {
		reject(w, 400)
		return
	}
	complete, _ := converter.CheckCompleteness(report.Source, report.Query)
	if !complete {
		reject(w, 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	a, err := h.bot.Assess(ctx, token)
	now := time.Now()
	age := now.Sub(a.Created)
	if err != nil || !a.Valid || math.IsNaN(a.Score) || a.Score < h.config.MinimumScore || a.Score > 1 || a.Action != "report_query" || a.Hostname != host || age < -5*time.Second || age > 2*time.Minute {
		reject(w, 403)
		return
	}
	fingerprint := fingerprint(report)
	duplicate, available := h.reserve(fingerprint, now)
	if duplicate {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"accepted":true}`)
		return
	}
	if !available {
		reject(w, 429)
		return
	}
	identity := make([]byte, 16)
	if _, err = rand.Read(identity); err != nil {
		h.finish(fingerprint, false)
		reject(w, 503)
		return
	}
	stored := StoredReport{Report: report, ID: hex.EncodeToString(identity), Fingerprint: fingerprint, ReceivedAt: now.UTC()}
	if h.writer.Write(ctx, stored) != nil {
		h.finish(fingerprint, false)
		reject(w, 503)
		return
	}
	h.finish(fingerprint, true)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(202)
	_, _ = io.WriteString(w, `{"accepted":true}`)
}

func (h *Handler) issueCSRF(w http.ResponseWriter) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		reject(w, 503)
		return
	}
	token := base64.RawURLEncoding.EncodeToString(value)
	http.SetCookie(w, &http.Cookie{Name: "__Host-csrf", Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 600})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"csrfToken": token})
}

// Host-only __Host cookies cannot be planted by sibling domains. Explicit
// Origin validation remains mandatory; neither a cookie nor SameSite is enough.
// The token is short-lived browser state, not a session or user identifier.
func validCSRF(r *http.Request) bool {
	if len(r.Header.Values("X-CSRF-Token")) != 1 {
		return false
	}
	header, ok := decodeCSRF(r.Header.Get("X-CSRF-Token"))
	if !ok {
		return false
	}
	var cookie []byte
	count := 0
	for _, c := range r.Cookies() {
		if c.Name == "__Host-csrf" {
			count++
			cookie, ok = decodeCSRF(c.Value)
			if !ok {
				return false
			}
		}
	}
	return count == 1 && subtle.ConstantTimeCompare(header, cookie) == 1
}
func decodeCSRF(value string) ([]byte, bool) {
	if len(value) != 43 {
		return nil, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return b, err == nil && len(b) == 32
}

func exactSchema(body []byte) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil || len(top) != 10 {
		return false
	}
	for _, key := range []string{"schemaVersion", "source", "target", "query", "status", "diagnostics", "versions", "consent", "completed", "requestId"} {
		if _, ok := top[key]; !ok {
			return false
		}
	}
	var diagnostics []map[string]json.RawMessage
	if json.Unmarshal(top["diagnostics"], &diagnostics) != nil {
		return false
	}
	for _, d := range diagnostics {
		for key := range d {
			switch key {
			case "severity", "code", "message", "line", "column":
			default:
				return false
			}
		}
		for _, key := range []string{"severity", "code", "message"} {
			if _, ok := d[key]; !ok {
				return false
			}
		}
	}
	return true
}
func (h *Handler) rateAllowed(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.window.IsZero() || now.Sub(h.window) >= time.Minute {
		h.window = now
		h.count = 0
	}
	if h.count >= h.config.MaxPerMinute {
		return false
	}
	h.count++
	return true
}
func (h *Handler) reserve(key string, now time.Time) (bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, e := range h.recent {
		if !e.pending && now.Sub(e.at) >= 10*time.Minute {
			delete(h.recent, k)
		}
	}
	if e, ok := h.recent[key]; ok {
		return !e.pending, !e.pending
	}
	if len(h.recent) >= h.config.MaxCacheEntries {
		var oldest string
		var at time.Time
		for k, e := range h.recent {
			if !e.pending && (oldest == "" || e.at.Before(at)) {
				oldest = k
				at = e.at
			}
		}
		if oldest == "" {
			return false, false
		}
		delete(h.recent, oldest)
	}
	h.recent[key] = cacheEntry{at: now, pending: true}
	return false, true
}
func (h *Handler) finish(key string, success bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !success {
		delete(h.recent, key)
		return
	}
	e := h.recent[key]
	e.pending = false
	h.recent[key] = e
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var codePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,96}$`)

func language(s string) bool {
	switch s {
	case "sigma", "kql", "eql", "spl", "fql", "leql":
		return true
	}
	return false
}
func validateReport(r Report) bool {
	if r.SchemaVersion != 1 || !language(r.Source) || !language(r.Target) || (r.Status != "error" && r.Status != "unsupported") || !r.Consent || !r.Completed || !idPattern.MatchString(r.RequestID) || len(r.Query) > converter.SourceByteLimit(r.Source) || strings.TrimSpace(r.Query) == "" || !utf8.ValidString(r.Query) || strings.ContainsRune(r.Query, utf8.RuneError) || len(r.Diagnostics) > 16 || r.Diagnostics == nil || len(r.Versions) == 0 || len(r.Versions) > 6 {
		return false
	}
	for _, d := range r.Diagnostics {
		if (d.Severity != "info" && d.Severity != "warning" && d.Severity != "error") || !codePattern.MatchString(d.Code) || strings.TrimSpace(d.Message) == "" || len(d.Message) > converter.DiagnosticMessageByteLimit() || d.Line < 0 || d.Line > MaxQueryBytes || d.Column < 0 || d.Column > MaxQueryBytes {
			return false
		}
	}
	for k, v := range r.Versions {
		if !language(k) || len(v) == 0 || len(v) > 128 || strings.ContainsAny(v, "\r\n\x00") {
			return false
		}
	}
	return true
}
func fingerprint(r Report) string {
	r.RequestID = ""
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Reject duplicate fields anywhere in the JSON document, before decoding into
// structs (encoding/json otherwise silently takes the last property).
func uniqueJSON(body []byte) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if jsonValue(d, 0) != nil {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
func jsonValue(d *json.Decoder, depth int) error {
	if depth > 12 {
		return errors.New("depth")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		keys := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || keys[name] {
				return errors.New("duplicate field")
			}
			keys[name] = true
			if err = jsonValue(d, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err = jsonValue(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return errors.New("delimiter")
	}
	_, err = d.Token()
	return err
}
