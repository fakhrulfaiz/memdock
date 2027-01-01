// Package retrieval fuses lexical (BM25), graph (PPR), and future vector signals with RRF and Ebbinghaus decay.
package retrieval

import (
	"strings"
	"unicode"
)

var englishStopwords = map[string]struct{}{
	"about": {}, "after": {}, "also": {}, "and": {}, "any": {}, "are": {},
	"been": {}, "before": {}, "being": {}, "between": {}, "both": {}, "but": {},
	"can": {}, "could": {}, "did": {}, "does": {}, "doing": {}, "done": {},
	"for": {}, "from": {}, "had": {}, "has": {}, "have": {}, "having": {},
	"her": {}, "here": {}, "hers": {}, "him": {}, "his": {}, "how": {},
	"into": {}, "its": {}, "just": {}, "like": {}, "likely": {}, "more": {},
	"most": {}, "not": {}, "now": {}, "off": {}, "once": {}, "only": {},
	"other": {}, "our": {}, "out": {}, "over": {}, "own": {}, "she": {},
	"should": {}, "some": {}, "still": {}, "such": {}, "than": {}, "that": {},
	"the": {}, "their": {}, "them": {}, "then": {}, "there": {}, "these": {},
	"they": {}, "this": {}, "those": {}, "through": {}, "too": {}, "under": {},
	"until": {}, "very": {}, "was": {}, "were": {}, "what": {}, "when": {},
	"where": {}, "which": {}, "while": {}, "who": {}, "whom": {}, "why": {},
	"will": {}, "with": {}, "would": {}, "you": {}, "your": {},
}

// SanitizeFTSQuery converts arbitrary user/agent text into a safe SQLite FTS5 MATCH expression.
// Every extracted token is wrapped in double quotes (with internal quotes escaped) and joined with OR,
// preventing FTS5 syntax errors on operators like AND/OR/NOT, punctuation like C++, colons, or unbalanced quotes.
// Common English stopwords are filtered unless every token in the query is a stopword.
func SanitizeFTSQuery(raw string) string {
	var allTokens []string
	var contentTokens []string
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
		quoted := `"` + escaped + `"`
		allTokens = append(allTokens, quoted)
		if _, isStop := englishStopwords[strings.ToLower(tok)]; !isStop {
			contentTokens = append(contentTokens, quoted)
		}
	}

	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()

	tokens := contentTokens
	if len(tokens) == 0 {
		tokens = allTokens
	}
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) > 32 {
		tokens = tokens[:32]
	}
	return strings.Join(tokens, " OR ")
}
