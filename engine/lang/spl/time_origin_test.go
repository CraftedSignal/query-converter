package spl_test

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// The SPL reader recognizes its ISO-or-number conversion as a canonical
// time conversion. It must keep that source language's numeric fallback:
// year-only text fails the full ISO formats, so tonumber supplies 2024.
// Kusto's interpretation as January 1 of that year is a different value.
// Failure modes: rewriting the SPL call as a KQL date; losing its fallback;
// changing an own-language plan while writing it back.
func TestOwnTimeConversionKeepsNumericFallback(t *testing.T) {
	const conversion = `coalesce(strptime("2024", "%Y-%m-%dT%H:%M:%S.%N%Z"), strptime("2024", "%Y-%m-%dT%H:%M:%S%Z"), tonumber("2024"))`
	const source = `search index=main | eval t=` + conversion
	const want = "search index=main\n| eval t=" + conversion
	out := spl.Write(spl.Read(source))
	if out.Text != want {
		t.Errorf("native SPL:\n%s\nwant:\n%s", out.Text, want)
	}
	if len(out.Notes) != 0 || len(out.Carried) != 0 {
		t.Errorf("an own-language conversion needs no note or carried part: %+v", out)
	}
	if agreement, difference := translate.Agree("spl", source, "spl", out.Text); agreement != translate.Same {
		t.Errorf("own conversion changed: %s\n%s", agreement, difference)
	}
}
