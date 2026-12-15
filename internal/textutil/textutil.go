// Package textutil holds small string helpers shared across cc-stand binaries.
package textutil

import "strings"

// Truncate shortens s to at most w display runes, appending an ellipsis when it
// cuts. Trailing newlines are stripped and w<=0 yields an empty string.
func Truncate(s string, w int) string {
	s = strings.TrimRight(s, "\n")
	if w <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= w {
		return s
	}
	if w <= 1 {
		return string(r[:w])
	}
	return string(r[:w-1]) + "…"
}
