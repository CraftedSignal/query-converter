package converter

import (
	"runtime"
	"testing"
)

func TestExactDecimalKeysPreserveValueWithoutFloatRounding(t *testing.T) {
	for _, f := range []struct {
		text, coefficient, exponent string
		negative                    bool
	}{
		{"1.500", "15", "-1", false},
		{"15e-1", "15", "-1", false},
		{"-0.00e9999", "0", "0", false},
		{"+2.5e+4", "25", "3", false},
		{"9007199254740993", "9007199254740993", "0", false},
		{"0x100", "256", "0", false},
		{"-1.25e-30", "125", "-32", true},
	} {
		got, ok := decimalKey(f.text)
		if !ok || got.coefficient != f.coefficient || got.exponent != f.exponent || got.negative != f.negative {
			t.Fatalf("exact value %q: %+v valid%t", f.text, got, ok)
		}
	}
}

func TestHugeExponentNormalizationDoesNotExpandItsMagnitude(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, ok := decimalKey("1e1000000000")
	runtime.ReadMemStats(&after)
	if !ok || got.coefficient != "1" || got.exponent != "1000000000" {
		t.Fatalf("huge finite decimal spelling lost: %+v valid%t", got, ok)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		t.Fatalf("numeric normalization expanded exponent: allocated%d bytes", allocated)
	}
}
