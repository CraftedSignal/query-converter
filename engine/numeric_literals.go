package converter

import (
	"math/big"
	"strings"
)

type conversionResourceError struct{ message string }

func (e *conversionResourceError) Error() string { return e.message }

// plainDecimalSpelling moves the decimal point using exact coefficient/exponent
// text. Check the native byte budget before allocating any exponent-sized text.
func plainDecimalSpelling(text string, budget int) (string, bool) {
	key, ok := decimalKey(text)
	if !ok {
		return "", false
	}
	if key.coefficient == "0" {
		return "0", budget >= 1
	}
	exponent, ok := new(big.Int).SetString(key.exponent, 10)
	if !ok || !exponent.IsInt64() {
		return "", false
	}
	shift := exponent.Int64()
	// This bound also prevents int64 overflow when adding coefficient length.
	if shift > int64(budget) || shift < -int64(budget) {
		return "", false
	}
	point := int64(len(key.coefficient)) + shift
	size := int64(len(key.coefficient))
	switch {
	case point <= 0:
		size += 2 - point // leading zero, decimal point and padding
	case point < int64(len(key.coefficient)):
		size++
	default:
		size = point
	}
	if key.negative {
		size++
	}
	if size > int64(budget) {
		return "", false
	}
	var output strings.Builder
	output.Grow(int(size))
	if key.negative {
		output.WriteByte('-')
	}
	switch {
	case point <= 0:
		output.WriteString("0.")
		output.WriteString(strings.Repeat("0", int(-point)))
		output.WriteString(key.coefficient)
	case point < int64(len(key.coefficient)):
		output.WriteString(key.coefficient[:int(point)])
		output.WriteByte('.')
		output.WriteString(key.coefficient[int(point):])
	default:
		output.WriteString(key.coefficient)
		output.WriteString(strings.Repeat("0", int(point)-len(key.coefficient)))
	}
	return output.String(), true
}

func validateNumericLiteral(text, language string) error {
	if language == "spl" {
		if _, ok := plainDecimalSpelling(text, SourceByteLimit(language)); !ok {
			return &conversionResourceError{"The exact numeric operand exceeds the target parser's native byte budget."}
		}
	}
	return nil
}

func numericLiteralFor(text, language string) string {
	if language == "spl" {
		// validateNumericLiteral runs before emission. No floating-point round
		// trip or opaque scalar inference is involved in this spelling change.
		value, _ := plainDecimalSpelling(text, SourceByteLimit(language))
		return value
	}
	return normalizeNumber(text)
}
