package kb

import (
	"bytes"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// ExtractHTMLText strips tags, scripts, and styles from HTML and returns clean readable text
// (turning h1..h6 into Markdown headings so ChunkDocument preserves document structure).
func ExtractHTMLText(raw []byte) string {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return string(raw)
	}
	var out strings.Builder
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, skip bool) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" || tag == "noscript" {
				return
			}
			switch tag {
			case "h1", "h2", "h3", "h4", "h5", "h6":
				out.WriteString("\n# ")
			case "p", "div", "li", "br", "tr", "section", "article":
				out.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode && !skip {
			txt := strings.TrimSpace(n.Data)
			if txt != "" {
				if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") && !strings.HasSuffix(out.String(), "# ") {
					out.WriteByte(' ')
				}
				out.WriteString(txt)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, skip)
		}
	}
	walk(doc, false)
	return strings.TrimSpace(out.String())
}

// ExtractPDFText performs lightweight pure-Go text extraction from uncompressed PDF text operators
// (parenthesized PDF strings inside BT...ET blocks). Falls back cleanly if a PDF is binary/compressed.
func ExtractPDFText(raw []byte) string {
	var out strings.Builder
	inParen := false
	escaped := false
	var cur strings.Builder

	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if !inParen {
			if b == '(' {
				inParen = true
				escaped = false
				cur.Reset()
			}
			continue
		}
		if escaped {
			switch b {
			case 'n':
				cur.WriteByte('\n')
			case 'r', 't':
				cur.WriteByte(' ')
			default:
				cur.WriteByte(b)
			}
			escaped = false
			continue
		}
		if b == '\\' {
			escaped = true
			continue
		}
		if b == ')' {
			inParen = false
			s := strings.TrimSpace(cur.String())
			if len(s) >= 2 && isMostlyPrintable(s) {
				if out.Len() > 0 {
					out.WriteByte(' ')
				}
				out.WriteString(s)
			}
			continue
		}
		if b >= 32 && b <= 126 {
			cur.WriteByte(b)
		}
	}
	return strings.TrimSpace(out.String())
}

func isMostlyPrintable(s string) bool {
	printable, letters := 0, 0
	for _, r := range s {
		if unicode.IsPrint(r) {
			printable++
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			letters++
		}
	}
	return printable == len([]rune(s)) && letters > 0
}
