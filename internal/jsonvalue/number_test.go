package jsonvalue

import (
	"strings"
	"testing"
)

func TestNumberParsesBoundedJSONExactly(t *testing.T) {
	for _, tc := range []struct{ source, fraction string }{
		{"0", "0"}, {"-0", "0"}, {"9007199254740993", "9007199254740993"},
		{"900719925474099300e-2", "9007199254740993"}, {"-1.01e-3", "-101/100000"},
		{"1e+000099", "1" + strings.Repeat("0", 99)},
		{"1E-99", "1/1" + strings.Repeat("0", 99)},
		{strings.Repeat("9", 64), strings.Repeat("9", 64)},
	} {
		value, ok := Number(tc.source)
		if !ok || value.RatString() != tc.fraction {
			t.Errorf("Number(%q) = %v, %v, want %s", tc.source, value, ok, tc.fraction)
		}
	}
}

func TestNumberRejectsNonNumericAndOverBudgetInput(t *testing.T) {
	for _, input := range []string{
		"", " ", " 1", "+1", "01", "1/2", "1x", "1.0e", "1e--1", "1e100", "1e-100", "1e+0000100",
		"1e9999999999999999", "0e1234567", strings.Repeat("9", 65), "NaN", "Infinity", "false", "null", "[]", "{}", "\"1\"",
	} {
		if got, ok := Number(input); ok || got != nil {
			t.Errorf("Number(%q) = %v, %v, want rejection", input, got, ok)
		}
	}
}
