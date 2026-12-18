package converter

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ConvertJSON is the single WASM bridge boundary. It has no I/O or logging.
func ConvertJSON(input string) string {
	var request Request
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.DisallowUnknownFields()
	valid := len(input) <= limits.MaxJSONBytes && utf8.ValidString(input) && validSurrogates(input)
	if valid {
		valid = decoder.Decode(&request) == nil
		if valid {
			var extra any
			valid = decoder.Decode(&extra) == io.EOF
		}
	}
	var response Response
	if valid {
		response = Convert(request)
	} else {
		response = Response{Status: "error", Diagnostics: diagnostic("invalid-request", "Expected one bounded JSON conversion request with the documented fields and valid Unicode."), Versions: versions()}
	}
	data, _ := json.Marshal(response)
	return string(data)
}

// encoding/json replaces lone UTF-16 surrogate escapes with U+FFFD. Refuse
// those requests instead of translating a silently changed string literal.
func validSurrogates(input string) bool {
	for i := 0; i < len(input); i++ {
		if input[i] != '\\' {
			continue
		}
		i++
		if i >= len(input) {
			return false
		}
		if input[i] != 'u' {
			continue
		}
		if i+4 >= len(input) {
			return false
		}
		n, err := strconv.ParseUint(input[i+1:i+5], 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if n >= 0xdc00 && n <= 0xdfff {
			return false
		}
		if n < 0xd800 || n > 0xdbff {
			continue
		}
		if i+6 >= len(input) || input[i+1] != '\\' || input[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(input[i+3:i+7], 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}
