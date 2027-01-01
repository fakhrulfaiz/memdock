package domain

import (
	"fmt"
	"strings"
)

// NormalizeCategories trims whitespace, drops empties, and deduplicates category tags (case-preserving).
func NormalizeCategories(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		key := strings.ToLower(c)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MatchesCategory reports whether want is empty or present (case-insensitive) in cats.
func MatchesCategory(cats []string, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	for _, c := range cats {
		if strings.EqualFold(strings.TrimSpace(c), want) {
			return true
		}
	}
	return false
}

// MatchesMetadata reports whether meta satisfies all key/value or operator predicates in filters.
// Supported forms:
//   - {"env": "prod"}                         -> exact match (string/number/bool)
//   - {"tag": {"$in": ["a", "b"]}}            -> value matches any item in list
//   - {"tag": {"$ne": "draft"}}               -> value not equal (missing key also satisfies $ne)
//   - {"note": {"$contains": "k8s"}}          -> case-insensitive substring match
func MatchesMetadata(meta map[string]any, filters map[string]any) bool {
	if len(filters) == 0 {
		return true
	}
	for key, cond := range filters {
		actual, exists := meta[key]
		if opMap, ok := cond.(map[string]any); ok && isOperatorMap(opMap) {
			for op, want := range opMap {
				switch op {
				case "$eq":
					if !exists || !metaEqual(actual, want) {
						return false
					}
				case "$ne":
					if exists && metaEqual(actual, want) {
						return false
					}
				case "$in":
					if !exists || !metaIn(actual, want) {
						return false
					}
				case "$contains":
					if !exists || actual == nil {
						return false
					}
					needle := strings.ToLower(fmt.Sprint(want))
					if needle != "" && !strings.Contains(strings.ToLower(fmt.Sprint(actual)), needle) {
						return false
					}
				default:
					// Unknown operator fails closed.
					return false
				}
			}
			continue
		}
		if !exists || !metaEqual(actual, cond) {
			return false
		}
	}
	return true
}

func isOperatorMap(m map[string]any) bool {
	if len(m) == 0 {
		return false
	}
	for k := range m {
		if strings.HasPrefix(k, "$") {
			return true
		}
	}
	return false
}

func metaEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if ba, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && ba == bb
	}
	if _, ok := b.(bool); ok {
		return false
	}
	if sa, ok := a.(string); ok {
		sb, ok := b.(string)
		return ok && sa == sb
	}
	if _, ok := b.(string); ok {
		return false
	}
	// Compare numbers via float64 so int(3) == float64(3) across JSON decode boundaries.
	if fa, ok := asFloat64(a); ok {
		if fb, ok := asFloat64(b); ok {
			return fa == fb
		}
		return false
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func metaIn(actual, list any) bool {
	switch xs := list.(type) {
	case []any:
		for _, item := range xs {
			if metaEqual(actual, item) {
				return true
			}
		}
	case []string:
		for _, item := range xs {
			if metaEqual(actual, item) {
				return true
			}
		}
	}
	return false
}

func asFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	default:
		return 0, false
	}
}
