package main

import "unicode"

// hiddenDisplayRune reports a character that must never reach a line a
// person reads: control characters, line and paragraph separators, and the
// direction marks, embeddings, overrides and isolates that reorder text.
func hiddenDisplayRune(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r >= '\u202a' && r <= '\u202e' ||
		r >= '\u2066' && r <= '\u2069' || r == '\u061c' || r == '\u200e' || r == '\u200f'
}
