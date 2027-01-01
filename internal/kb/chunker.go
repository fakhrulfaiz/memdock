// Package kb indexes and watches local documentation/code folders into the Knowledge Base (strictly separated from Memory).
package kb

import (
	"strings"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

const defaultMaxChunkChars = 900

// ChunkDocument splits text into heading-aware chunks capped around maxChars while preserving
// Markdown heading context on every chunk.
func ChunkDocument(text string, maxChars int) []domain.KBChunk {
	if maxChars <= 0 {
		maxChars = defaultMaxChunkChars
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	var chunks []domain.KBChunk
	var heading string
	var buf strings.Builder

	flush := func() {
		body := strings.TrimSpace(buf.String())
		buf.Reset()
		if body == "" {
			return
		}
		chunks = append(chunks, domain.KBChunk{
			ChunkIndex: len(chunks),
			Heading:    heading,
			Text:       body,
			TokenCount: len(strings.Fields(body)),
		})
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") && isMarkdownHeading(trimmed) {
			flush()
			heading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			continue
		}
		if buf.Len() > 0 && buf.Len()+len(line)+1 > maxChars {
			flush()
		}
		if buf.Len() > 0 {
			buf.WriteByte('\n')
		}
		buf.WriteString(line)
	}
	flush()
	return chunks
}

func isMarkdownHeading(trimmed string) bool {
	i := 0
	for i < len(trimmed) && i < 6 && trimmed[i] == '#' {
		i++
	}
	return i > 0 && i < len(trimmed) && trimmed[i] == ' '
}
