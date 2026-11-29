package docs

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestMarkdownRelationshipsEscapedMarkdown(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          []string
	}{
		{"escaped link label", "\\[example](fake.md) [real](real.md)", []string{"real.md"}},
		{"escaped code opener", "\\` [real](real.md) `", []string{"real.md"}},
		{"escaped destination parentheses", "[real](guide\\(v2\\).md)", []string{"guide(v2).md"}},
		{"even backslashes before link", "\\\\[real](real.md)", []string{"real.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, markdownLinks("start.md", tc.content)) })
	}
}

func TestMarkdownRelationshipsUnclosedAngleLink(t *testing.T) {
	require.Equal(t, []string{}, markdownLinks("start.md", "[not a link](<fake.md> \"unterminated"))
}

func TestMarkdownRelationshipsInlineTripleBackticksAreNotFence(t *testing.T) {
	require.Equal(t, []string{"next.md", "real.md"}, markdownLinks("start.md", "```example``` [real](real.md)\n[next](next.md)"))
}

func TestMarkdownRelationshipsInlineLinkTitles(t *testing.T) {
	for _, content := range []string{
		"[real](real.md 'title')",
		"[real](real.md (title))",
		"[real](<real.md> 'title')",
	} {
		t.Run(content, func(t *testing.T) { require.Equal(t, []string{"real.md"}, markdownLinks("start.md", content)) })
	}
}

func TestMarkdownRelationshipsSyntaxMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          []string
	}{
		{"nested label", "[**Guide** [v2]](real.md)", []string{"real.md"}},
		{"reference link", "[Guide][ref]\n\n[ref]: real.md", []string{"real.md"}},
		{"image", "![Guide](fake.md)", []string{}},
		{"linked image", "[![icon](fake.md)](real.md)", []string{"real.md"}},
		{"quoted fence", "> ~~~md\n> [example](fake.md)\n> ~~~\n\n[real](real.md)", []string{"real.md"}},
		{"nested list fence", "- item\n\n  ~~~md\n  [example](fake.md)\n  ~~~\n\n[real](real.md)", []string{"real.md"}},
		{"inline html comment", "text <!-- [hidden](fake.md) --> [real](real.md)", []string{"real.md"}},
		{"comment block includes closing line", "<!-- [hidden](fake.md) --> [example](also-fake.md)\n\n[real](real.md)", []string{"real.md"}},
		{"html block", "<pre>\n[example](fake.md)\n</pre>\n\n[real](real.md)", []string{"real.md"}},
		{"entity in filename", "[real](guide&amp;notes.md)", []string{"guide&notes.md"}},
		{"angle spaces", "[real](<guide notes.md>)", []string{"guide notes.md"}},
		{"multiline title", "[real](real.md\n\"title\")", []string{"real.md"}},
		{"unclosed bare title", "[example](fake.md \"title", []string{}},
		{"garbage after title", "[example](<fake.md> \"title\" garbage)", []string{}},
		{"self fragment", "[self](start.md#x)", []string{}},
		{"path escape", "[bad](%2e%2e/outside.md)", []string{}},
		{"external entity scheme", "[bad](https&colon;//example.org/x.md)", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, markdownLinks("start.md", tc.content)) })
	}
}

func TestMarkdownRelationshipsSyntaxReachesLiveContext(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	for p, content := range map[string]string{
		"start.md":     "```example```\n[Next](next.md 'title') [Paren](guide\\(v2\\).md)\n\\[literal](fake.md)",
		"next.md":      "next",
		"guide(v2).md": "parentheses",
		"back.md":      "[Start][entry]\n\n[entry]: start.md",
		"fake.md":      "fake",
	} {
		_, err := svc.Update(ctx, p, content, nil)
		require.NoError(t, err)
	}
	out, err := svc.RelatedContext(ctx, "start.md", "", 1, 8000)
	require.NoError(t, err)
	require.ElementsMatch(t, []Relation{{"start.md", "next.md", true}, {"start.md", "guide(v2).md", true}, {"back.md", "start.md", true}}, out.Relations)
	paths := map[string]bool{}
	for _, section := range out.Sections {
		paths[section.Path] = true
	}
	require.Equal(t, map[string]bool{"start.md": true, "next.md": true, "guide(v2).md": true, "back.md": true}, paths)
}

func FuzzMarkdownRelationshipsRemainLocal(f *testing.F) {
	for _, seed := range []string{"[x](a.md)", "`[x](b.md)`", "<!-- [x](c.md) -->", "[x](%2e%2e/out.md)", "[x](<a.md> 'title')", "\\` [x](a.md) `"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		if len(content) > 32768 {
			t.Skip()
		}
		seen := map[string]bool{}
		for _, target := range markdownLinks("guides/start.md", content) {
			_, err := ResolvePath("/docs", target)
			require.NoError(t, err)
			require.NotEqual(t, "guides/start.md", target)
			require.False(t, seen[target])
			seen[target] = true
		}
	})
}
