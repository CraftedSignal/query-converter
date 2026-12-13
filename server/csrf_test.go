package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var testCSRF = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))

func addCSRF(r *http.Request) {
	r.Header.Set("X-CSRF-Token", testCSRF)
	r.AddCookie(&http.Cookie{Name: "__Host-csrf", Value: testCSRF})
}
func csrfRequest(h http.Handler) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "https://query-reports.craftedsignal.io/v1/csrf", nil)
	r.Header.Set("Origin", "https://convert.craftedsignal.io")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestCSRFTokenCookieAndCredentialedCORS(t *testing.T) {
	h, w, bot := fixture(t)
	first := csrfRequest(h)
	if first.Code != 200 {
		t.Fatalf("CSRF endpoint %d", first.Code)
	}
	if first.Header().Get("Access-Control-Allow-Origin") != "https://convert.craftedsignal.io" || first.Header().Get("Access-Control-Allow-Credentials") != "true" || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(first.Header())
	}
	var payload struct {
		Token string `json:"csrfToken"`
	}
	if json.Unmarshal(first.Body.Bytes(), &payload) != nil {
		t.Fatal("bad token JSON")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload.Token)
	if err != nil || len(decoded) != 32 {
		t.Fatal("token must contain 32 random bytes")
	}
	cookies := first.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("unexpected cookies")
	}
	cookie := cookies[0]
	if cookie.Name != "__Host-csrf" || cookie.Value != payload.Token || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Domain != "" || cookie.MaxAge != 600 {
		t.Fatalf("unsafe cookie %+v", cookie)
	}
	second := csrfRequest(h)
	if second.Body.String() == first.Body.String() {
		t.Fatal("CSRF token not refreshed")
	}
	if bot.calls != 0 || len(w.reports) != 0 || len(h.recent) != 0 {
		t.Fatal("CSRF endpoint must not assess/log/store query or user state")
	}
	body, _ := json.Marshal(validReport())
	req := httptest.NewRequest("POST", "https://query-reports.craftedsignal.io/v1/reports", bytes.NewReader(body))
	req.Header.Set("Origin", "https://convert.craftedsignal.io")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bot-Token", "token")
	req.Header.Set("X-CSRF-Token", payload.Token)
	req.AddCookie(cookie)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 202 {
		t.Fatalf("cookie/header pair rejected %d", res.Code)
	}
}
func TestMissingMismatchedAndAmbiguousCSRFFailClosed(t *testing.T) {
	cases := map[string]func(*http.Request){
		"missing cookie": func(r *http.Request) { r.Header.Del("Cookie") },
		"missing header": func(r *http.Request) { r.Header.Del("X-CSRF-Token") },
		"bad header":     func(r *http.Request) { r.Header.Set("X-CSRF-Token", "bad") },
		"mismatch": func(r *http.Request) {
			r.Header.Set("X-CSRF-Token", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
		},
		"duplicate cookie":            func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "__Host-csrf", Value: testCSRF}) },
		"duplicate header":            func(r *http.Request) { r.Header.Add("X-CSRF-Token", testCSRF) },
		"oversized":                   func(r *http.Request) { r.Header.Set("X-CSRF-Token", strings.Repeat("a", 10000)) },
		"cookie alone foreign origin": func(r *http.Request) { r.Header.Set("Origin", "https://foreign.craftedsignal.io") },
		"old Pages origin":            func(r *http.Request) { r.Header.Set("Origin", "https://craftedsignal.github.io") },
		"runapp host":                 func(r *http.Request) { r.Host = "query-converter-reports-123.europe-west1.run.app" },
		"host with port":              func(r *http.Request) { r.Host = "query-reports.craftedsignal.io:443" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h, w, bot := fixture(t)
			body, _ := json.Marshal(validReport())
			r := httptest.NewRequest("POST", "https://query-reports.craftedsignal.io/v1/reports", bytes.NewReader(body))
			r.Header.Set("Origin", "https://convert.craftedsignal.io")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Bot-Token", "token")
			addCSRF(r)
			mutate(r)
			res := httptest.NewRecorder()
			h.ServeHTTP(res, r)
			if res.Code != 403 {
				t.Fatalf("got %d", res.Code)
			}
			if bot.calls != 0 || len(w.reports) != 0 {
				t.Fatal("bad CSRF reached cloud services")
			}
		})
	}
}
func TestCSRFEndpointHasStrictBoundaryAndBoundedRate(t *testing.T) {
	cases := []struct {
		method, path, origin, host string
		status                     int
	}{
		{"GET", "/v1/csrf?query=never", "https://convert.craftedsignal.io", "query-reports.craftedsignal.io", 400},
		{"GET", "/v1/csrf", "https://craftedsignal.github.io", "query-reports.craftedsignal.io", 403},
		{"GET", "/v1/csrf", "https://convert.craftedsignal.io.evil.example", "query-reports.craftedsignal.io", 403},
		{"GET", "/v1/csrf", "", "query-reports.craftedsignal.io", 403},
		{"GET", "/v1/csrf", "https://convert.craftedsignal.io", "direct.run.app", 403},
		{"POST", "/v1/csrf", "https://convert.craftedsignal.io", "query-reports.craftedsignal.io", 405},
	}
	for _, c := range cases {
		t.Run(c.method+c.path+c.origin+c.host, func(t *testing.T) {
			h, _, _ := fixture(t)
			r := httptest.NewRequest(c.method, "https://query-reports.craftedsignal.io"+c.path, nil)
			r.Header.Set("Origin", c.origin)
			r.Host = c.host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.status || w.Header().Get("Set-Cookie") != "" {
				t.Fatalf("invalid CSRF request accepted %d", w.Code)
			}
		})
	}
	h, _, _ := fixture(t)
	h.config.MaxPerMinute = 2
	if csrfRequest(h).Code != 200 || csrfRequest(h).Code != 200 || csrfRequest(h).Code != 429 {
		t.Fatal("CSRF work is not rate bounded")
	}
}

func TestCredentialedCSRFPreflightAndUnexpectedHeader(t *testing.T) {
	for _, c := range []struct {
		path, method, headers string
		status                int
	}{
		{"/v1/csrf", "GET", "", 204},
		{"/v1/reports", "POST", "content-type,x-csrf-token,x-bot-token", 204},
		{"/v1/csrf", "POST", "", 405},
		{"/v1/reports", "POST", "x-unapproved", 403},
	} {
		t.Run(c.path+c.method+c.headers, func(t *testing.T) {
			h, _, bot := fixture(t)
			r := httptest.NewRequest("OPTIONS", "https://query-reports.craftedsignal.io"+c.path, nil)
			r.Header.Set("Origin", "https://convert.craftedsignal.io")
			r.Header.Set("Access-Control-Request-Method", c.method)
			r.Header.Set("Access-Control-Request-Headers", c.headers)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.status || w.Header().Get("Access-Control-Allow-Credentials") != "true" || w.Header().Get("Set-Cookie") != "" || bot.calls != 0 {
				t.Fatalf("unexpected preflight %d %v", w.Code, w.Header())
			}
		})
	}
}
