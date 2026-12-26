package docs

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/alist-org/alist/v3/internal/errs"
	"github.com/blevesearch/bleve/v2"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Parse Markdown structure once, then accept only local document links.
// The shared parser keeps per-document state in its parsing context.
var relationshipMarkdown = goldmark.New()

func markdownLinks(p, content string) []string {
	_, start := markdownMetadata(content)
	root := relationshipMarkdown.Parser().Parse(text.NewReader([]byte(content[start:])))
	seen := map[string]bool{}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if _, image := node.(*ast.Image); image {
			return ast.WalkSkipChildren, nil
		}
		link, ok := node.(*ast.Link)
		if !ok {
			return ast.WalkContinue, nil
		}
		raw := util.URLEscape(link.Destination, true)
		u, err := url.Parse(string(raw))
		if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" || strings.ContainsAny(u.Path, "\\\x00") {
			return ast.WalkContinue, nil
		}
		target := path.Clean(path.Join(path.Dir(p), u.Path))
		if strings.HasPrefix(u.Path, "/") {
			target = strings.TrimPrefix(path.Clean(u.Path), "/")
		}
		if _, err := ResolvePath("/docs", target); err == nil && target != p {
			seen[target] = true
		}
		return ast.WalkContinue, nil
	})
	out := make([]string, 0, len(seen))
	for target := range seen {
		out = append(out, target)
	}
	sort.Strings(out)
	return out
}

type documentRelation struct {
	Path     string   `json:"path"`
	Revision string   `json:"revision"`
	Links    []string `json:"links"`
}

// Related reads one stored representative per document. Links are stored as
// JSON as well as indexed terms so old dynamic mappings need no migration.
func (i *Index) related(p string) ([]documentRelation, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	q := bleve.NewMatchPhraseQuery(p)
	q.SetField("links")
	own := bleve.NewTermQuery(p)
	own.SetField("path")
	req := bleve.NewSearchRequest(bleve.NewDisjunctionQuery(q, own))
	req.Size = 100
	req.Fields = []string{"path", "revision", "links"}
	seen := map[string]bool{}
	out := []documentRelation{}
	for {
		res, err := i.index.Search(req)
		if err != nil {
			return nil, err
		}
		for _, hit := range res.Hits {
			paths := storedStrings(hit.Fields["path"])
			if len(paths) == 0 || seen[paths[0]] {
				continue
			}
			links := storedStrings(hit.Fields["links"])
			relevant := paths[0] == p
			for _, target := range links {
				relevant = relevant || target == p
			}
			if !relevant {
				continue
			}
			seen[paths[0]] = true
			rev, _ := hit.Fields["revision"].(string)
			out = append(out, documentRelation{Path: paths[0], Revision: rev, Links: links})
			if len(out) >= 21 {
				return out, nil
			}
		}
		if len(res.Hits) < req.Size {
			break
		}
		req.From += len(res.Hits)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Path < out[b].Path })
	return out, nil
}

var errContextLimit = errors.New("context document limit reached")

type RelatedSection struct {
	Path     string `json:"path"`
	Revision string `json:"revision"`
	Chunk
}
type RelatedContext struct {
	Sections  []RelatedSection `json:"sections"`
	Relations []Relation       `json:"relations"`
	Truncated bool             `json:"truncated"`
}
type Relation struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Exists bool   `json:"exists"`
}

func (s *Service) RelatedContext(ctx context.Context, p, sectionID string, depth, budget int) (RelatedContext, error) {
	out := RelatedContext{Sections: []RelatedSection{}, Relations: []Relation{}}

	if depth == 0 {
		depth = 1
	}
	if depth < 1 || depth > 3 {
		return out, fmt.Errorf("depth must be between 1 and 3")
	}
	if budget == 0 {
		budget = s.config.ContextBudgetChars
	}
	if budget < 1 || budget > 16000 {
		return out, fmt.Errorf("budget_chars must be between 1 and 16000")
	}
	type node struct {
		p     string
		depth int
	}
	cache := map[string]ReadResult{}
	readOnly := func(target string) (ReadResult, error) {
		if value, ok := cache[target]; ok {
			if value.Revision == "" {
				return value, fmt.Errorf("document unavailable")
			}
			return value, nil
		}
		if len(cache) >= 20 {
			out.Truncated = true
			return ReadResult{}, errContextLimit
		}
		cache[target] = ReadResult{}
		read, err := s.readContextDocument(ctx, target)
		if err == nil {
			cache[target] = read
		}
		return read, err
	}
	_, pathErr := s.fullPath(p)
	if pathErr == nil {
		p = path.Clean(p)
		_, pathErr = readOnly(p)
		if pathErr != nil && (!errs.IsObjectNotFound(pathErr) || strings.Contains(p, "/")) {
			return out, pathErr
		}
	}
	if pathErr != nil {
		resolved, e := s.resolveID(p, readOnly)
		if e != nil {
			return out, e
		}
		p = resolved
	}

	queue := []node{{p, 0}}
	seen := map[string]bool{p: true}
	edges := map[string]bool{}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		n := queue[0]
		queue = queue[1:]
		read, err := readOnly(n.p)
		if err != nil {
			if n.depth == 0 {
				return out, err
			}
			continue
		}
		chunks := ChunkMarkdown(read.Content, s.config.ChunkChars)
		if n.depth == 0 && sectionID != "" {
			selected := []Chunk{}
			for _, c := range chunks {
				if c.ID == sectionID {
					selected = append(selected, c)
				}
			}
			if len(selected) == 0 {
				return out, fmt.Errorf("document section not found")
			}
			chunks = selected
		}
		for _, c := range chunks {
			runes := []rune(c.Content)
			if len(out.Sections) > 0 {
				budget -= 2
			}
			if budget <= 0 {
				out.Truncated = true
				return out, nil
			}
			if len(runes) > budget {
				c.Content = string(runes[:budget])
				out.Truncated = true
			}
			budget -= len([]rune(c.Content))
			out.Sections = append(out.Sections, RelatedSection{Path: n.p, Revision: read.Revision, Chunk: c})
		}
		if budget <= 0 {
			out.Truncated = true
			return out, nil
		}
		if n.depth >= depth {
			continue
		}
		related, err := s.index.related(n.p)
		if err != nil {
			return out, err
		}
		targets := map[string]bool{}
		links := markdownLinks(n.p, read.Content)
		for _, target := range links {
			if _, ok := cache[target]; !ok && len(cache) >= 20 {
				out.Truncated = true
				break
			}
			targets[target] = true
			key := n.p + "\x00" + target
			if !edges[key] {
				_, e := readOnly(target)
				out.Relations = append(out.Relations, Relation{n.p, target, e == nil})
				edges[key] = true
			}
		}
		for _, r := range related {
			if _, ok := cache[r.Path]; !ok && len(cache) >= 20 {
				out.Truncated = true
				break
			}
			if r.Path == n.p {
				continue
			}
			current, e := readOnly(r.Path)
			if e != nil || current.Revision != r.Revision {
				continue
			}
			targets[r.Path] = true
			key := r.Path + "\x00" + n.p
			if !edges[key] {
				out.Relations = append(out.Relations, Relation{r.Path, n.p, true})
				edges[key] = true
			}
		}
		ordered := make([]string, 0, len(targets))
		for target := range targets {
			ordered = append(ordered, target)
		}
		sort.Strings(ordered)
		for _, target := range ordered {
			if !seen[target] {
				if len(seen) >= 20 {
					out.Truncated = true
					continue
				}
				seen[target] = true
				queue = append(queue, node{target, n.depth + 1})
			}
		}
	}
	return out, nil
}

func (s *Service) resolveID(id string, readOnly func(string) (ReadResult, error)) (string, error) {
	if id == "" || strings.ContainsAny(id, "/\\") {
		return "", fmt.Errorf("invalid document path or id")
	}
	i := s.index
	i.mu.Lock()
	q := bleve.NewTermQuery(revisionKey(id))
	q.SetField("doc_id_key")
	req := bleve.NewSearchRequest(q)
	req.Size = 100
	req.Fields = []string{"path", "doc_id", "revision"}
	candidates := map[string]string{}
	for {
		res, err := i.index.Search(req)
		if err != nil {
			i.mu.Unlock()
			return "", err
		}
		for _, hit := range res.Hits {
			if hit.Fields["doc_id"] == id {
				p, _ := hit.Fields["path"].(string)
				r, _ := hit.Fields["revision"].(string)
				candidates[p] = r
			}
		}
		if len(res.Hits) < req.Size {
			break
		}
		req.From += len(res.Hits)
	}
	i.mu.Unlock()
	found := ""
	for p, r := range candidates {
		read, err := readOnly(p)
		if errors.Is(err, errContextLimit) {
			return "", err
		}
		if err != nil || read.Revision != r {
			continue
		}
		if found != "" {
			return "", fmt.Errorf("ambiguous document id %q; use an explicit path", id)
		}
		found = p
	}
	if found == "" {
		return "", fmt.Errorf("document path or id not found")
	}
	return found, nil
}

// Decode into memory only: context expansion never normalizes files in storage.
func (s *Service) readContextDocument(ctx context.Context, p string) (ReadResult, error) {
	full, err := s.fullPath(p)
	if err != nil {
		return ReadResult{}, err
	}
	raw, _, truncated, err := s.readBytes(ctx, full, 0, 0)
	if err != nil {
		return ReadResult{}, err
	}
	if truncated {
		return ReadResult{}, fmt.Errorf("document exceeds maximum readable size")
	}
	content, _, err := normalizeMarkdownEncoding(raw)
	if err != nil {
		return ReadResult{}, err
	}
	return ReadResult{Content: string(content), Revision: revision(content), Size: int64(len(content))}, nil
}
