package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxReviewBasisChars counts Unicode code points after trimming whitespace.
const MaxReviewBasisChars = 1000

// ReviewBasis is internal, operator-facing Markdown, never outbound content.
// A scalar decoder preserves strict decoding of the enclosing action and avoids
// promoting UnmarshalJSON through the embedded ActionRequest in persisted Action.
type ReviewBasis string

func NormalizeReviewBasis(value string) (ReviewBasis, error) {
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("review_basis: invalid UTF-8")
	}
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > MaxReviewBasisChars {
		return "", fmt.Errorf("review_basis: exceeds %d Unicode characters", MaxReviewBasisChars)
	}
	return ReviewBasis(value), nil
}

func (basis *ReviewBasis) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		*basis = ""
		return nil
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("review_basis: invalid UTF-8")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("review_basis: expected a JSON string or null")
	}
	// encoding/json replaces unpaired UTF-16 surrogates silently. Check the
	// original escapes; literal U+FFFD and valid surrogate pairs remain valid.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if code < 0xD800 || code > 0xDFFF {
			continue
		}
		if code > 0xDBFF || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return fmt.Errorf("review_basis: unpaired Unicode surrogate")
		}
		low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if low < 0xDC00 || low > 0xDFFF {
			return fmt.Errorf("review_basis: unpaired Unicode surrogate")
		}
		i += 6
	}
	normalized, err := NormalizeReviewBasis(value)
	if err != nil {
		return err
	}
	*basis = normalized
	return nil
}
