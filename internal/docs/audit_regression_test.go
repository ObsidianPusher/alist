package docs

import (
	"context"
	"testing"

	"github.com/alist-org/alist/v3/internal/fs"
	"github.com/stretchr/testify/require"
)

func TestUpdateSectionPreservesSurroundingWhitespace(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	before, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	rev, err := svc.Update(ctx, "README.md", "# H\n  hello\n", &before.Revision)
	require.NoError(t, err)
	_, err = svc.UpdateSection(ctx, "README.md", "section-1-1200", "NEW", rev)
	require.NoError(t, err)
	after, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "# H\n  NEW\n", after.Content)
}

func TestQueryRefillsAfterDiscardingStaleHits(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	_, err := svc.Update(ctx, "aaa.md", "needle", nil)
	require.NoError(t, err)
	_, err = svc.Update(ctx, "zzz.md", "needle", nil)
	require.NoError(t, err)
	hits, err := svc.SearchMode("needle", "", "all", 1)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	full, err := svc.fullPath(hits[0].Path)
	require.NoError(t, err)
	require.NoError(t, fs.Remove(ctx, full))
	for _, mode := range []string{"all", "any", ""} {
		result, err := svc.Query("needle", "", mode, 1, 100)
		require.NoError(t, err)
		require.Len(t, result.Results, 1, "mode=%q must find the remaining live document", mode)
		require.NotEqual(t, hits[0].Path, result.Results[0].Path)
	}
}

func TestUnifiedPatchPreservesHeaderLikeHunkLines(t *testing.T) {
	for _, tc := range []struct{ name, source, patch, want string }{
		{"delete", "--title\nold\n", "--- a/doc.md\n+++ b/doc.md\n@@ -1,2 +1 @@\n---title\n-old\n+new", "new\n"},
		{"add", "old\n", "@@ -1 +1,2 @@\n-old\n+++title\n+new", "++title\nnew\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := applyUnifiedPatch(tc.source, tc.patch)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
