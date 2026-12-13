package converter

import (
	"runtime/debug"
	"testing"
)

func TestReportedParserVersionsFollowCompiledDependencyUpdates(t *testing.T) {
	info := &debug.BuildInfo{Deps: []*debug.Module{
		{Path: "example.com/unrelated", Version: "v9.9.9"},
		{Path: "github.com/craftedsignal/fql-parser", Version: "v2.0.0"},
		{Path: "github.com/craftedsignal/eql-parser", Version: "v1.0.0"},
		{Path: "github.com/craftedsignal/kql-parser", Version: "v3.0.0"},
		{Path: "github.com/craftedsignal/spl-parser", Version: "v4.0.0"},
		{Path: "github.com/craftedsignal/sigma-parser", Version: "v5.0.0"},
		{Path: "github.com/craftedsignal/leql-parser", Version: "v6.0.0"},
	}}
	want := map[string]string{"eql": "v1.0.0", "fql": "v2.0.0", "kql": "v3.0.0", "spl": "v4.0.0", "sigma": "v5.0.0", "leql": "v6.0.0"}
	reported := versionsFromBuildInfo(info)
	if len(reported) != 6 {
		t.Fatalf("expected six parser versions: %v", reported)
	}
	for language, version := range want {
		if reported[language] != version {
			t.Fatalf("%s: got %q want compiled %q", language, reported[language], version)
		}
	}
	// An automatic dependency bump must be reflected without editing a second
	// manifest, and must not mutate responses that have already been returned.
	info.Deps[1].Version = "v2.1.0"
	updated := versionsFromBuildInfo(info)
	if updated["fql"] != "v2.1.0" || updated["eql"] != "v1.0.0" || reported["fql"] != "v2.0.0" {
		t.Fatalf("dependency update or response ownership lost: before=%v after=%v", reported, updated)
	}
}

func TestVersionReportingDoesNotInventMissingOrReplacedPins(t *testing.T) {
	missing := versionsFromBuildInfo(nil)
	if len(missing) != 6 {
		t.Fatalf("missing language keys: %v", missing)
	}
	for language, version := range missing {
		if version != "unknown" {
			t.Fatalf("missing build metadata invented %s version %q", language, version)
		}
	}
	info := &debug.BuildInfo{Deps: []*debug.Module{
		{Path: "github.com/craftedsignal/eql-parser", Version: "v1.0.0", Replace: &debug.Module{Path: "github.com/craftedsignal/eql-parser", Version: "v1.1.0"}},
		{Path: "github.com/craftedsignal/fql-parser", Version: "v2.0.0", Replace: &debug.Module{Path: "../local-parser"}},
	}}
	reported := versionsFromBuildInfo(info)
	if reported["eql"] != "v1.1.0" || reported["fql"] != "(devel)" || reported["kql"] != "unknown" {
		t.Fatalf("reported stale pins or exposed local paths: %v", reported)
	}
}
