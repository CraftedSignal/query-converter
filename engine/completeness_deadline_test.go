package converter

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// These callback-driven controls isolate deadline orchestration; native and
// public parser behavior is specified by the separate integration fixtures.
func TestCompletenessSharedDeadlineAndFallback(t *testing.T) {
	success := parsedSource{complete: true}
	refusal := parsedSource{complete: false}
	resource := parsedSource{complete: false, resource: true}
	deadline := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name, language                  string
		cancelBefore                    bool
		primaryResult, fallbackResult   parsedSource
		primaryCancels, fallbackCancels bool
		wantPrimary, wantFallback       int
		want                            parsedSource
	}{
		{name: "sigma refusal falls back", language: "sigma", primaryResult: refusal, fallbackResult: success, wantPrimary: 1, wantFallback: 1, want: success},
		{name: "primary resource never falls back", language: "sigma", primaryResult: resource, fallbackResult: success, wantPrimary: 1, want: resource},
		{name: "canceled before primary", language: "sigma", cancelBefore: true, primaryResult: success, fallbackResult: success, want: resource},
		{name: "canceled between phases", language: "sigma", primaryCancels: true, primaryResult: refusal, fallbackResult: success, wantPrimary: 1, want: resource},
		{name: "canceled during fallback overrides success", language: "sigma", primaryResult: refusal, fallbackCancels: true, fallbackResult: success, wantPrimary: 1, wantFallback: 1, want: resource},
		{name: "primary success skips fallback", language: "sigma", primaryResult: success, fallbackResult: refusal, wantPrimary: 1, want: success},
		{name: "other language refusal skips fallback", language: "kql", primaryResult: refusal, fallbackResult: success, wantPrimary: 1, want: refusal},
		{name: "incomplete invalid primary is authoritative", language: "sigma", primaryResult: parsedSource{complete: false, invalid: "contradiction"}, fallbackResult: success, wantPrimary: 1, want: parsedSource{complete: false, invalid: "contradiction"}},
		{name: "complete invalid primary is authoritative", language: "sigma", primaryResult: parsedSource{complete: true, invalid: "contradiction"}, fallbackResult: success, wantPrimary: 1, want: parsedSource{complete: true, invalid: "contradiction"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			if tc.cancelBefore {
				cancel()
			}
			primaryCalls, fallbackCalls := 0, 0
			verify := func(got context.Context, language, query string) {
				t.Helper()
				if got != ctx {
					t.Error("callback did not receive the exact shared context")
				}
				gotDeadline, ok := got.Deadline()
				if !ok || !gotDeadline.Equal(deadline) {
					t.Errorf("deadline = %v, %v; want %v", gotDeadline, ok, deadline)
				}
				if language != tc.language || query != "source" {
					t.Errorf("callback input = %q, %q", language, query)
				}
			}
			primary := func(got context.Context, language, query string) parsedSource {
				primaryCalls++
				verify(got, language, query)
				if tc.primaryCancels {
					cancel()
				}
				return tc.primaryResult
			}
			fallback := func(got context.Context, language, query string) parsedSource {
				fallbackCalls++
				verify(got, language, query)
				if tc.fallbackCancels {
					cancel()
				}
				return tc.fallbackResult
			}
			got := parseCompletenessContext(ctx, tc.language, "source", primary, fallback)
			if primaryCalls != tc.wantPrimary || fallbackCalls != tc.wantFallback {
				t.Errorf("calls primary=%d fallback=%d; want %d, %d", primaryCalls, fallbackCalls, tc.wantPrimary, tc.wantFallback)
			}
			if tc.want.resource {
				if got.complete || !got.resource {
					t.Errorf("resource result = %+v; want incomplete and resource", got)
				}
			} else if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("result = %+v; want %+v", got, tc.want)
			}
			if tc.want.invalid != "" {
				status, diagnostics := parseStatus(got)
				if status != "error" || len(diagnostics) != 1 || diagnostics[0].Code != "invalid-source" || diagnostics[0].Message != tc.want.invalid {
					t.Errorf("invalid classification = %q, %+v", status, diagnostics)
				}
			}
			if tc.want.resource {
				status, diagnostics := parseStatus(got)
				if status != "error" || len(diagnostics) != 1 || diagnostics[0].Code != "resource-limit" {
					t.Errorf("resource classification = %q, %+v", status, diagnostics)
				}
			}
		})
	}
}
