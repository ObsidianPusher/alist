package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfiguredChunkSizeIsSharedByIndexReadContextAndEdit(t *testing.T) {
	svc := setupListService(t)
	require.NoError(t, json.Unmarshal([]byte(`{"chunk_chars":8}`), &svc.config))
	ctx := context.Background()
	rev, err := svc.Update(ctx, "chunk.md", "abcdefghijklmnopqrstuvwx", nil)
	require.NoError(t, err)
	outline, err := svc.Outline(ctx, "chunk.md")
	require.NoError(t, err)
	require.Len(t, outline.Sections, 3)
	sectionID := outline.Sections[1].ID
	read, err := svc.ReadSection(ctx, "chunk.md", sectionID, 0)
	require.NoError(t, err)
	require.Equal(t, "ijklmnop", read.Chunks[0].Content)
	query, err := svc.Query("ijklmnop", "", "all", 1, 100)
	require.NoError(t, err)
	require.Len(t, query.Results, 1)
	require.Equal(t, sectionID, query.Results[0].SectionID)
	linked, err := svc.RelatedContext(ctx, "chunk.md", sectionID, 1, 100)
	require.NoError(t, err)
	require.Equal(t, "ijklmnop", linked.Sections[0].Content)
	_, err = svc.UpdateSection(ctx, "chunk.md", sectionID, "replacement", rev)
	require.NoError(t, err)
	updated, err := svc.Read(ctx, "chunk.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "abcdefghreplacementqrstuvwx", updated.Content)
	require.NoError(t, svc.Rebuild(ctx))
	query, err = svc.Query("abcdefgh", "", "all", 1, 100)
	require.NoError(t, err)
	require.Len(t, query.Results, 1)
}

func TestConfiguredQueryDefaultsAllowRequestOverrides(t *testing.T) {
	svc := setupListService(t)
	require.NoError(t, json.Unmarshal([]byte(`{"default_search_limit":2,"query_budget_chars":12}`), &svc.config))
	for n := 0; n < 4; n++ {
		_, err := svc.Update(context.Background(), fmt.Sprintf("query%d.md", n), "needle searchable content", nil)
		require.NoError(t, err)
	}
	result, err := svc.Query("needle", "", "all", 0, 0)
	require.NoError(t, err)
	require.Len(t, result.Results, 2)
	require.Len(t, []rune(result.Context), 12)
	result, err = svc.Query("needle", "", "all", 3, 30)
	require.NoError(t, err)
	require.Len(t, result.Results, 3)
	require.Len(t, []rune(result.Context), 30)
	result, err = svc.Query("needle", "", "all", 3, 120)
	require.NoError(t, err)
	require.LessOrEqual(t, len([]rune(result.Context)), 120, "separators must count against the context budget")
}

func TestConfiguredRelatedContextBudgetAllowsRequestOverride(t *testing.T) {
	svc := setupListService(t)
	require.NoError(t, json.Unmarshal([]byte(`{"context_budget_chars":6}`), &svc.config))
	_, err := svc.Update(context.Background(), "budget.md", "abcdefghijklmnop", nil)
	require.NoError(t, err)
	result, err := svc.RelatedContext(context.Background(), "budget.md", "", 1, 0)
	require.NoError(t, err)
	require.Equal(t, "abcdef", result.Sections[0].Content)
	require.True(t, result.Truncated)
	result, err = svc.RelatedContext(context.Background(), "budget.md", "", 1, 10)
	require.NoError(t, err)
	require.Equal(t, "abcdefghij", result.Sections[0].Content)
}

func TestChunkReloadRejectsStaleSectionEdits(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	for _, sizes := range [][2]int{{8, 12}, {1200, 8}, {8, 1200}} {
		p := fmt.Sprintf("layout-%d-%d.md", sizes[0], sizes[1])
		svc.config.ChunkChars = sizes[0]
		rev, err := svc.Update(ctx, p, "abcdefghijklmnopqrstuvwx", nil)
		require.NoError(t, err)
		outline, err := svc.Outline(ctx, p)
		require.NoError(t, err)
		oldID := outline.Sections[0].ID
		svc.config.ChunkChars = sizes[1]
		_, err = svc.UpdateSection(ctx, p, oldID, "WRONG", rev)
		require.Error(t, err, "a stale section ID must not replace a different span")
		_, err = svc.Append(ctx, p, oldID, "WRONG", rev)
		require.Error(t, err, "a stale section ID must not append at a different boundary")
		read, err := svc.Read(ctx, p, 0, 0)
		require.NoError(t, err)
		require.Equal(t, "abcdefghijklmnopqrstuvwx", read.Content)
		outline, err = svc.Outline(ctx, p)
		require.NoError(t, err)
		_, err = svc.UpdateSection(ctx, p, outline.Sections[0].ID, "correct", rev)
		require.NoError(t, err, "fresh section IDs must remain editable")
	}
}
