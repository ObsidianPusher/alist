package docs

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestMetadataSearchAndRanking(t *testing.T) {
	idx, err := OpenIndex(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, idx.Close()) })
	require.NoError(t, idx.Upsert("body.md", "派车接单", "v1"))
	require.NoError(t, idx.Upsert("guide.md", "---\ntitle: 派车接单\naliases: [司机任务入口]\ntags: [运输业务]\n---\n# Guide\n\n操作说明", "v2"))
	for _, q := range []string{"司机任务入口", "运输业务", "派车接单"} {
		hits, err := idx.Search(q, "", "all", 10)
		require.NoError(t, err)
		require.NotEmpty(t, hits, q)
		require.Equal(t, "guide.md", hits[0].Path, q)
		require.Equal(t, "操作说明", hits[0].Snippet)
	}
}

func TestMetadataIsNotBodyAndCannotJoinAliases(t *testing.T) {
	idx, err := OpenIndex(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, idx.Close()) })
	require.NoError(t, idx.Upsert("guide.md", "---\naliases: [启动, 检查]\ntags: [运输]\n---\n正文", "v1"))
	for _, mode := range []string{"all", "exact"} {
		hits, err := idx.Search("启动检查", "", mode, 10)
		require.NoError(t, err)
		require.Empty(t, hits)
	}
	chunks := ChunkMarkdown("---\ntitle: 标题\n---\n# Guide\n\n正文", 1200)
	require.Len(t, chunks, 1)
	require.Equal(t, "正文", chunks[0].Content)
	require.Equal(t, "正文", "---\ntitle: 标题\n---\n# Guide\n\n正文"[chunks[0].Start:chunks[0].End])
}

func TestMetadataFallbackAndReplacement(t *testing.T) {
	idx, err := OpenIndex(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, idx.Close()) })
	require.NoError(t, idx.Upsert("业务入口.md", "只有正文", "v1"))
	hits, err := idx.Search("业务入口", "", "all", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.NoError(t, idx.Upsert("业务入口.md", "---\naliases: [旧入口]\n---\n正文", "v2"))
	hits, err = idx.Search("旧入口", "", "all", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.NoError(t, idx.Upsert("业务入口.md", "正文", "v3"))
	hits, err = idx.Search("旧入口", "", "all", 10)
	require.NoError(t, err)
	require.Empty(t, hits)
}

func TestMetadataTitleOnlyDocumentIsSearchable(t *testing.T) {
	idx, err := OpenIndex(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, idx.Close()) })
	require.NoError(t, idx.Upsert("empty.md", "---\ntitle: 业务指南\n---\n# Guide\n", "v1"))
	hits, err := idx.Search("业务指南", "", "all", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
}

func TestContextStableIDSurvivesMoveAndRejectsAmbiguity(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	rev, err := svc.Update(ctx, "start.md", "---\nid: transport-dispatch\n---\n业务正文", nil)
	require.NoError(t, err)
	require.NoError(t, svc.Move(ctx, "start.md", "renamed.md", rev))
	out, err := svc.RelatedContext(ctx, "transport-dispatch", "", 1, 100)
	require.NoError(t, err)
	require.Equal(t, "renamed.md", out.Sections[0].Path)
	_, err = svc.Update(ctx, "duplicate.md", "---\nid: transport-dispatch\n---\n重复标识", nil)
	require.NoError(t, err)
	_, err = svc.RelatedContext(ctx, "transport-dispatch", "", 1, 100)
	require.Error(t, err)
}

func TestQueryReportsStrictAndPartialMatches(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	_, err := svc.Update(ctx, "query.md", "# 启动检查\n\nNACOS_ADDR", nil)
	require.NoError(t, err)
	strict, err := svc.Query("启动检查", "", "", 5, 100)
	require.NoError(t, err)
	require.Len(t, strict.Results, 1)
	require.Equal(t, "strict", strict.Results[0].MatchType)
	partial, err := svc.Query("启动检查 missingqxv", "", "", 5, 100)
	require.NoError(t, err)
	require.Len(t, partial.Results, 1)
	require.Equal(t, "partial", partial.Results[0].MatchType)
}

func TestContextIDIsNotAffectedByStopwords(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	_, err := svc.Update(ctx, "id.md", "---\nid: the\n---\n正文", nil)
	require.NoError(t, err)
	out, err := svc.RelatedContext(ctx, "the", "", 1, 100)
	require.NoError(t, err)
	require.Equal(t, "id.md", out.Sections[0].Path)
}
