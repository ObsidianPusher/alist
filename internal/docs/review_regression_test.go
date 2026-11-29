package docs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCRLFFrontmatterSupportsMetadataAndSourceOffsets(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	const content = "---\r\nid: windows-guide\r\ntitle: 业务指南\r\naliases: [业务入口]\r\ntags: [运输业务]\r\n---\r\n# Guide\r\n\r\n正文"
	_, err := svc.Update(ctx, "crlf.md", content, nil)
	require.NoError(t, err)
	out, err := svc.RelatedContext(ctx, "windows-guide", "", 1, 100)
	require.NoError(t, err)
	require.Len(t, out.Sections, 1)
	section := out.Sections[0]
	require.Equal(t, "正文", section.Content)
	require.Equal(t, "正文", content[section.Start:section.End])
	for _, q := range []string{"业务指南", "业务入口", "运输业务"} {
		hits, err := svc.Query(q, "", "all", 5, 100)
		require.NoError(t, err)
		require.Len(t, hits.Results, 1)
		require.Equal(t, "正文", hits.Results[0].Snippet)
	}
	read, err := svc.Read(ctx, "crlf.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, content, read.Content)
}

func TestMarkdownLinksIgnoreTabIndentedCode(t *testing.T) {
	for _, prefix := range []string{"\t", " \t", "  \t", "   \t", "    "} {
		require.Equal(t, []string{"real.md"}, markdownLinks("guide.md", prefix+"[example](fake.md)\n[Real](real.md)"), prefix)
	}
}

func TestContextMarkdownLikeIDFallbackPreservesExistingPathPriority(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	rev, err := svc.Update(ctx, "actual.md", "---\nid: stable.md\n---\nID 正文", nil)
	require.NoError(t, err)
	out, err := svc.RelatedContext(ctx, "stable.md", "", 1, 100)
	require.NoError(t, err)
	require.Equal(t, "actual.md", out.Sections[0].Path)
	require.Equal(t, rev, out.Sections[0].Revision)
	_, err = svc.Update(ctx, "stable.md", "实际路径正文", nil)
	require.NoError(t, err)
	out, err = svc.RelatedContext(ctx, "stable.md", "", 1, 100)
	require.NoError(t, err)
	require.Equal(t, "stable.md", out.Sections[0].Path)
	require.Equal(t, "实际路径正文", out.Sections[0].Content)
}
