package docs

import (
	"bytes"
	"fmt"
	"github.com/alist-org/alist/v3/internal/fs"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
	"path"

	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestRelatedContextFollowsLiveLinksAndBacklinks(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	_, err := svc.Update(ctx, "guides/start.md", "# Start\n\n[Next](next.md) [Missing](missing.md)", nil)
	require.NoError(t, err)
	_, err = svc.Update(ctx, "guides/next.md", "# Next\n\n[Start](start.md)", nil)
	require.NoError(t, err)
	_, err = svc.Update(ctx, "back.md", "[Start](guides/start.md)", nil)
	require.NoError(t, err)
	out, err := svc.RelatedContext(ctx, "guides/start.md", "", 1, 8000)
	require.NoError(t, err)
	paths := []string{}
	for _, s := range out.Sections {
		paths = append(paths, s.Path)
		require.NotEmpty(t, s.Revision)
	}
	require.ElementsMatch(t, []string{"guides/start.md", "guides/next.md", "back.md"}, paths)
	require.Contains(t, out.Relations, Relation{"guides/start.md", "guides/missing.md", false})
	old, err := svc.Read(ctx, "back.md", 0, 0)
	require.NoError(t, err)
	_, err = svc.Update(ctx, "back.md", "unrelated", &old.Revision)
	require.NoError(t, err)
	out, err = svc.RelatedContext(ctx, "guides/start.md", "", 1, 8000)
	require.NoError(t, err)
	for _, s := range out.Sections {
		require.NotEqual(t, "back.md", s.Path)
	}
}

func TestRelatedContextBudgetCannotReturnMoreContentThanRequested(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	_, err := svc.Update(ctx, "entry.md", "# Guide\n\n第一段落\n\n第二段落", nil)
	require.NoError(t, err)
	out, err := svc.RelatedContext(ctx, "entry.md", "", 1, 5)
	require.NoError(t, err)
	joined := ""
	for _, s := range out.Sections {
		if joined != "" {
			joined += "\n\n"
		}
		joined += s.Content
	}
	require.LessOrEqual(t, len([]rune(joined)), 5)
	require.True(t, out.Truncated)
}

func TestMarkdownLinksIgnoreNonRelationships(t *testing.T) {
	content := "[valid](next%20page.md#section) [root](/root.md) [bad](../../outside.md) ![image](image.md) [external](https://example.org/x.md) [fragment](#section)\n`[code](fake.md)`\n```md\n[fenced](fake2.md)\n```\n<!-- [hidden](comment.md) -->\n"
	require.Equal(t, []string{"guides/next page.md", "root.md"}, markdownLinks("guides/start.md", content))
}

func TestRelatedContextMissingSectionAndInvalidBounds(t *testing.T) {
	svc := setupListService(t)
	for _, tc := range []struct {
		section       string
		depth, budget int
	}{{"missing", 1, 100}, {"", 4, 100}, {"", 1, -1}} {
		_, err := svc.RelatedContext(context.Background(), "README.md", tc.section, tc.depth, tc.budget)
		require.Error(t, err)
	}
}

func TestRelatedContextDoesNotRewriteEncoding(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	full, err := svc.fullPath("bom.md")
	require.NoError(t, err)
	raw := []byte("\xef\xbb\xbf# Guide\n\n正文")
	require.NoError(t, fs.PutDirectly(ctx, path.Dir(full), &stream.FileStream{Obj: &model.Object{Name: "bom.md", Size: int64(len(raw))}, Reader: bytes.NewReader(raw)}))
	_, err = svc.RelatedContext(ctx, "bom.md", "", 1, 100)
	require.NoError(t, err)
	after, _, _, err := svc.readBytes(ctx, full, 0, 0)
	require.NoError(t, err)
	require.Equal(t, raw, after)
}

func TestRelatedContextLimitsExpansionBeforeReadingTargets(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	content := "x"
	for n := 0; n < 30; n++ {
		content += fmt.Sprintf(" [next](n%d.md)", n)
	}
	_, err := svc.Update(ctx, "many.md", content, nil)
	require.NoError(t, err)
	out, err := svc.RelatedContext(ctx, "many.md", "", 1, 1)
	require.NoError(t, err)
	require.Empty(t, out.Relations)
	require.True(t, out.Truncated)
	out, err = svc.RelatedContext(ctx, "many.md", "", 1, 8000)
	require.NoError(t, err)
	require.LessOrEqual(t, len(out.Relations), 19)
	require.True(t, out.Truncated)
}

func TestMarkdownLinksKeepRealLinksAfterCodeCommentExample(t *testing.T) {
	for _, example := range []string{"`<!--` is an opener.", "```html\n<!--\n```"} {
		require.Equal(t, []string{"next.md"}, markdownLinks("start.md", example+"\n[Next](next.md)"))
	}
}
func TestMarkdownLinksSupportBalancedParentheses(t *testing.T) {
	require.Equal(t, []string{"guide(v2).md"}, markdownLinks("start.md", "[Next](guide(v2).md)"))
}

func TestMarkdownLinksRecognizeIndentedCommentEnd(t *testing.T) {
	require.Equal(t, []string{"next.md"}, markdownLinks("start.md", "<!--\n    -->\n[Next](next.md)"))
}
func TestRelatedContextIDCandidatesShareReadLimit(t *testing.T) {
	svc := setupListService(t)
	for n := 0; n < 25; n++ {
		require.NoError(t, svc.index.Upsert(fmt.Sprintf("stale-%d.md", n), "---\nid: shared-id\n---\nold", "old"))
	}
	_, err := svc.RelatedContext(context.Background(), "shared-id", "", 1, 100)
	require.ErrorContains(t, err, "limit")
}

func TestMarkdownLinksIgnorePairedCodeSpans(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"multiline", "`example\n[example](fake.md)\n`\n[real](real.md)"},
		{"unequal runs", "`` ` [example](fake.md) ``\n[real](real.md)"},
		{"multiline comment example", "``example\ntext <!-- [example](fake.md)\n`` [real](real.md)"},
		{"unmatched opener", "` unmatched [real](real.md)"},
		{"different run is not closer", "` [example](fake.md) `` still code ` [real](real.md)"},
		{"comment backticks remain comment text", "text <!-- `\n--> [real](real.md)\n`"},
		{"blank paragraph boundary", "` unmatched\n\n[real](real.md) `"},
		{"fence boundary", "` unmatched\n~~~\n`\n[example](fake.md)\n~~~\n[real](real.md)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, []string{"real.md"}, markdownLinks("start.md", tc.content))
		})
	}
}

func TestRelatedContextExcludesCodeExampleBacklinks(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	for p, content := range map[string]string{
		"target.md":  "target",
		"example.md": "`example\n[example](target.md)\n`\n\n`` ` [example](target.md) ``",
		"real.md":    "[real](target.md)",
	} {
		_, err := svc.Update(ctx, p, content, nil)
		require.NoError(t, err)
	}
	out, err := svc.RelatedContext(ctx, "target.md", "", 1, 8000)
	require.NoError(t, err)
	require.Equal(t, []Relation{{From: "real.md", To: "target.md", Exists: true}}, out.Relations)
	for _, section := range out.Sections {
		require.NotEqual(t, "example.md", section.Path)
	}
}

func TestMarkdownLinksCodeSpansRespectBlockBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"heading", "unclosed `\n# [real](real.md) `"},
		{"indented heading", "unclosed `\n   ## [real](real.md) `"},
		{"bullet list", "unclosed `\n- [real](real.md) `"},
		{"star list", "unclosed `\n* [real](real.md) `"},
		{"plus list", "unclosed `\n+ [real](real.md) `"},
		{"ordered list", "unclosed `\n1. [real](real.md) `"},
		{"parenthesized list", "unclosed `\n1) [real](real.md) `"},
		{"quote", "unclosed `\n> [real](real.md) `"},
		{"setext heading", "unclosed `\n===\n[real](real.md) `"},
		{"dash rule", "unclosed `\n---\n[real](real.md) `"},
		{"star rule", "unclosed `\n* * *\n[real](real.md) `"},
		{"underscore rule", "unclosed `\n_ _ _\n[real](real.md) `"},
		{"heading ends on its line", "# unclosed `\n[real](real.md) `"},
		{"same quote paragraph", "> code `\n> [example](fake.md)\n> ` [real](real.md)"},
		{"same nested quote paragraph", "> > code `\n>> [example](fake.md)\n> > ` [real](real.md)"},
		{"list paragraph continuation", "- code `\n  [example](fake.md)\n  ` [real](real.md)"},
		{"ordinary continuation", "code `\n#hashtag [example](fake.md)\n2. continuation\n*emphasis*\n` [real](real.md)"},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, []string{"real.md"}, markdownLinks("start.md", tc.content)) })
	}
}

func TestMarkdownLinksRespectNumberedListItemBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"next numbered item", "1. unclosed `\n2. [real](real.md) `"},
		{"next parenthesized item", "1) unclosed `\n2) [real](real.md) `"},
		{"multi digit item", "9. unclosed `\n10. [real](real.md) `"},
		{"opener on continuation", "1. item\n   unclosed `\n2. [real](real.md) `"},
		{"quoted list", "> 1. unclosed `\n> 2. [real](real.md) `"},
		{"indented list", "  1. unclosed `\n  2. [real](real.md) `"},
		{"nested list", "- outer\n  1. unclosed `\n  2. [real](real.md) `"},
		{"empty next item", "1. unclosed `\n2.\n[real](real.md) `"},
		{"numbered text in ordinary paragraph", "text\n2. code `\n3. [example](fake.md)\n` [real](real.md)"},
		{"list after fenced block", "text\n~~~\nexample\n~~~\n9. unclosed `\n10. [real](real.md) `"},
		{"ordinary paragraph", "code `\n2. [example](fake.md)\n` [real](real.md)"},
		{"same item continuation", "1. code `\n   2. [example](fake.md)\n   ` [real](real.md)"},
		{"numbered continuation opener", "1. text\n   2. code `\n   3. [example](fake.md)\n   ` [real](real.md)"},
		{"second paragraph in same item", "1. first paragraph\n\n   unclosed `\n2. [real](real.md) `"},
		{"ordinary paragraph after list", "1. item\n\ntext `\n2. [example](fake.md)\n` [real](real.md)"},
		{"same item without code", "1. text\n   2. [real](real.md)"},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, []string{"real.md"}, markdownLinks("start.md", tc.content)) })
	}
}
