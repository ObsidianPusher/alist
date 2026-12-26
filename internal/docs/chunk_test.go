package docs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChunkMarkdownOffsetsMatchSourceAcrossWhitespaceAndSplits(t *testing.T) {
	for _, source := range []string{
		"# H\n  hello  \n",
		"# H\r\n  中文 正文  \r\n下一行\r\n",
		"# H\n" + strings.Repeat("中文 hello  ", 8) + "\n",
	} {
		previousEnd := 0
		for _, chunk := range ChunkMarkdown(source, 12) {
			require.GreaterOrEqual(t, chunk.Start, previousEnd)
			require.Equal(t, chunk.Content, source[chunk.Start:chunk.End])
			previousEnd = chunk.End
		}
	}
}

func TestChunkMarkdownUsesHeadingBreadcrumbAndParagraphBoundaries(t *testing.T) {
	chunks := ChunkMarkdown("# Guide\nintro\n\n## Install\nfirst\n\nsecond", 12)
	require.Len(t, chunks, 3)
	require.Equal(t, "Guide", chunks[0].Heading)
	require.Equal(t, "intro", chunks[0].Content)
	require.Equal(t, "Guide / Install", chunks[1].Heading)
	require.Equal(t, "first", chunks[1].Content)
	require.Equal(t, "second", chunks[2].Content)
	require.Equal(t, "section-2-12", chunks[1].ID)
}
