package docs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMoveRejectsExistingDestinationBeforeChangingSource(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	source, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)

	err = svc.Move(ctx, "README.md", "guides/intro.md", source.Revision)
	require.Error(t, err)
	after, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "root", after.Content)
	target, err := svc.Read(ctx, "guides/intro.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "intro", target.Content)
}

func TestMoveRejectsOccupiedIntermediateName(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	_, err := svc.Update(ctx, "guides/README.md", "keep intermediate", nil)
	require.NoError(t, err)
	source, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)

	err = svc.Move(ctx, "README.md", "guides/renamed.md", source.Revision)
	require.Error(t, err)
	after, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "root", after.Content)
	intermediate, err := svc.Read(ctx, "guides/README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "keep intermediate", intermediate.Content)
	_, err = svc.Read(ctx, "guides/renamed.md", 0, 0)
	require.Error(t, err)
}

func TestMoveRenamesWithinSameDirectory(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	source, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)

	require.NoError(t, svc.Move(ctx, "README.md", "renamed.md", source.Revision))
	_, err = svc.Read(ctx, "README.md", 0, 0)
	require.Error(t, err)
	after, err := svc.Read(ctx, "renamed.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "root", after.Content)
	require.Equal(t, source.Revision, after.Revision)
	_, err = svc.Append(ctx, "renamed.md", "", "next edit", after.Revision)
	require.NoError(t, err)
}

func TestPatchAppliesInsertionOnlyHunks(t *testing.T) {
	for _, tc := range []struct{ name, before, patch, want string }{
		{"start", "root\n", "@@ -0,0 +1 @@\n+新增首行\n", "新增首行\nroot\n"},
		{"middle", "first\nlast\n", "@@ -1,0 +2,2 @@\n+one\n+two\n", "first\none\ntwo\nlast\n"},
		{"end", "root\n", "@@ -1,0 +2 @@\n+tail\n", "root\ntail\n"},
		{"empty", "", "@@ -0,0 +1 @@\n+new\n", "new\n"},
		{"multiple", "first\nlast\n", "@@ -0,0 +1 @@\n+head\n@@ -2,0 +4 @@\n+tail\n", "head\nfirst\nlast\ntail\n"},
		{"delete then insert", "a\nb\nc\n", "@@ -1 +0,0 @@\n-a\n@@ -3,0 +3 @@\n+x\n", "b\nc\nx\n"},
		{"delete middle then insert", "a\nb\nc\n", "@@ -2 +1,0 @@\n-b\n@@ -3,0 +3 @@\n+x\n", "a\nc\nx\n"},
		{"delete end then insert", "a\nb\nc\n", "@@ -3 +2,0 @@\n-c\n@@ -3,0 +3 @@\n+x\n", "a\nb\nx\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := setupListService(t)
			ctx := context.Background()
			read, err := svc.Read(ctx, "README.md", 0, 0)
			require.NoError(t, err)
			rev, err := svc.Update(ctx, "README.md", tc.before, &read.Revision)
			require.NoError(t, err)
			next, err := svc.Patch(ctx, "README.md", "--- a/doc.md\n+++ b/doc.md\n"+tc.patch, rev)
			require.NoError(t, err)
			after, err := svc.Read(ctx, "README.md", 0, 0)
			require.NoError(t, err)
			require.Equal(t, tc.want, after.Content)
			require.Equal(t, next, after.Revision)
		})
	}
}

func TestPatchRejectsUnpositionedInsertion(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	read, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	_, err = svc.Patch(ctx, "README.md", "@@\n+ambiguous\n", read.Revision)
	require.Error(t, err)
	after, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "root", after.Content)
}

func TestChunkMarkdownKeepsFencedHeadingsAsContent(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"backticks", "```bash\n# 注释\n## 伪标题\n```"},
		{"tildes", "~~~sh\n# 注释\n## 伪标题\n~~~"},
		{"long fence", "````md\n```\n# 注释\n~~~\n## 伪标题\n````"},
		{"indented fence", "   ```bash\n# 注释\n## 伪标题\n   ```  "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chunks := ChunkMarkdown("# Guide\n\n"+tc.code+"\n\n## Real\n正文。\n", 1200)
			require.Len(t, chunks, 2)
			require.Equal(t, "Guide", chunks[0].Heading)
			require.Contains(t, chunks[0].Content, "# 注释")
			require.Contains(t, chunks[0].Content, "## 伪标题")
			require.Equal(t, "Guide / Real", chunks[1].Heading)
			require.Equal(t, "正文。", chunks[1].Content)
		})
	}
}
