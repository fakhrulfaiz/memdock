// Package retrieval fuses lexical (BM25), graph (PPR), and future vector signals with RRF and Ebbinghaus decay.
package retrieval

import (
	"strings"
	"unicode"
)

// SanitizeFTSQuery converts arbitrary user/agent text into a safe SQLite FTS5 MATCH expression.
// Every extracted token is wrapped in double quotes (with internal quotes escaped) and joined with OR,
// preventing FTS5 syntax errors on operators like AND/OR/NOT, punctuation like C++, colons, or unbalanced quotes.
func SanitizeFTSQuery(raw string) string {
	var tokens []string
	var cur strings.Builder

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		// Skip single-char noise unless it's a digit or CJK rune.
		if len([]rune(tok)) < 2 {
			r := []rune(tok)[0]
			if !unicode.IsDigit(r) && !unicode.Is(unicode.Han, r) {
				return
			}
		}
		escaped := strings.ReplaceAll(tok, `"`, `""`)
		tokens = append(tokens, `"`+escaped+`"`)
	}

	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()

	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) > 32 {
		tokens = tokens[:32]
	}
	return strings.Join(tokens, " OR ")
}
