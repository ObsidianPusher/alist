package docs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/blevesearch/bleve/v2"
	querypkg "github.com/blevesearch/bleve/v2/search/query"
)

type SearchResult struct {
	MatchedFields []string  `json:"matched_fields,omitempty"`
	MatchType     string    `json:"match_type,omitempty"`
	Path          string    `json:"path"`
	SectionID     string    `json:"section_id"`
	Heading       string    `json:"heading,omitempty"`
	Start         int       `json:"start"`
	End           int       `json:"end"`
	Snippet       string    `json:"snippet"`
	Score         float64   `json:"score"`
	Revision      string    `json:"revision"`
	Modified      time.Time `json:"modified"`
}
type Index struct {
	*sharedIndex
	closeOnce sync.Once
	closeErr  error
}

type sharedIndex struct {
	mu    sync.Mutex
	index bleve.Index
	dir   string
	refs  int
}

// Runtime reloads keep the old service alive until its requests finish.
// Share the underlying writer rather than opening the same file lock twice.
var indexPool = struct {
	sync.Mutex
	items map[string]*sharedIndex
}{items: make(map[string]*sharedIndex)}

type indexedDoc struct {
	DocIDKey   string    `json:"doc_id_key"`
	DocID      string    `json:"doc_id"`
	Links      []string  `json:"links"`
	Title      string    `json:"title"`
	Aliases    []string  `json:"aliases"`
	Tags       []string  `json:"tags"`
	Path       string    `json:"path"`
	PathSearch string    `json:"path_search"`
	SectionID  string    `json:"section_id"`
	Heading    string    `json:"heading"`
	Ordinal    int       `json:"ordinal"`
	Start      int       `json:"start"`
	End        int       `json:"end"`
	Content    string    `json:"content"`
	Revision   string    `json:"revision"`
	Modified   time.Time `json:"modified"`
}

// BleveType selects the keyword path mapping, including on existing indexes.
func (indexedDoc) BleveType() string { return "doc" }

func OpenIndex(dir string) (*Index, error) {
	if dir == "" {
		return nil, fmt.Errorf("mcp index_dir is required")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	indexPool.Lock()
	defer indexPool.Unlock()
	if shared := indexPool.items[dir]; shared != nil {
		shared.refs++
		return &Index{sharedIndex: shared}, nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return nil, err
	}
	idx, err := bleve.Open(dir)
	if err != nil {
		if entries, readErr := os.ReadDir(dir); readErr == nil && len(entries) == 0 {
			err = bleve.ErrorIndexPathDoesNotExist
		}
	}
	if err == bleve.ErrorIndexPathDoesNotExist {
		m := bleve.NewIndexMapping()
		d := bleve.NewDocumentMapping()
		d.AddFieldMappingsAt("path", bleve.NewKeywordFieldMapping())
		d.AddFieldMappingsAt("path_search", bleve.NewTextFieldMapping())
		d.AddFieldMappingsAt("section_id", bleve.NewKeywordFieldMapping())
		d.AddFieldMappingsAt("content", bleve.NewTextFieldMapping())
		m.AddDocumentMapping("doc", d)
		idx, err = bleve.New(dir, m)
	}
	if err != nil {
		return nil, err
	}
	shared := &sharedIndex{index: idx, dir: dir, refs: 1}
	indexPool.items[dir] = shared
	return &Index{sharedIndex: shared}, nil
}
func (i *Index) Close() error {
	i.closeOnce.Do(func() {
		indexPool.Lock()
		defer indexPool.Unlock()
		i.refs--
		if i.refs == 0 {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.closeErr = i.index.Close()
			delete(indexPool.items, i.dir)
		}
	})
	return i.closeErr
}
func (i *Index) Upsert(p, c, r string, chunkChars ...int) error {
	return i.UpsertAt(p, c, r, time.Now(), chunkChars...)
}
func (i *Index) UpsertAt(p, c, r string, modified time.Time, chunkChars ...int) error {
	size := defaultChunkChars
	if len(chunkChars) > 0 {
		size = chunkChars[0]
	}
	chunks := ChunkMarkdown(c, size)
	if len(chunks) > 0 {
		chunks[0].links = markdownLinks(p, c)
	}
	return i.Replace(p, r, modified, chunks)
}
func (i *Index) Replace(p, revision string, modified time.Time, chunks []Chunk) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	ids, err := i.documentIDs(p)
	if err != nil {
		return err
	}
	batch := i.index.NewBatch()
	for _, id := range ids {
		batch.Delete(id)
	}
	title := documentTitle(p, chunks)
	for _, chunk := range chunks {
		id := p + "#" + chunk.ID
		batch.Index(id, indexedDoc{DocIDKey: revisionKey(chunk.metadata.ID), DocID: chunk.metadata.ID, Links: chunk.links, Title: title, Aliases: chunk.metadata.Aliases, Tags: chunk.metadata.Tags, Path: p, PathSearch: p, SectionID: chunk.ID, Heading: chunk.Heading, Ordinal: chunk.Ordinal, Start: chunk.Start, End: chunk.End, Content: chunk.Content, Revision: revision, Modified: modified})
	}
	return i.index.Batch(batch)
}
func (i *Index) Delete(p string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	ids, err := i.documentIDs(p)
	if err != nil {
		return err
	}
	batch := i.index.NewBatch()
	for _, id := range ids {
		batch.Delete(id)
	}
	return i.index.Batch(batch)
}

// documentIDs requires i.mu. Legacy paths were analyzed with the default
// analyzer; verify stored paths so token-equivalent neighbors remain untouched.
func (i *Index) documentIDs(p string) ([]string, error) {
	q := bleve.NewTermQuery(p)
	q.SetField("path")
	legacy := bleve.NewMatchPhraseQuery(p)
	legacy.SetField("path")
	legacy.Analyzer = "standard"
	req := bleve.NewSearchRequest(bleve.NewDisjunctionQuery(q, legacy))
	req.Size = 10000
	req.Fields = []string{"path"}
	ids := make([]string, 0)
	for {
		res, err := i.index.Search(req)
		if err != nil {
			return nil, err
		}
		for _, hit := range res.Hits {
			if hit.Fields["path"] == p {
				ids = append(ids, hit.ID)
			}
		}
		if len(res.Hits) < req.Size {
			break
		}
		req.From += len(res.Hits)
	}
	return ids, nil
}
func (i *Index) Search(q, prefix, mode string, limit int) ([]SearchResult, error) {
	return i.search(q, prefix, mode, limit, nil)
}

// accept runs without mu held because validating storage can update the index.
func (i *Index) search(q, prefix, mode string, limit int, accept func(SearchResult) bool) ([]SearchResult, error) {
	if limit < 1 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}
	var query querypkg.Query
	searchTerms := strings.Fields(strings.ToLower(q))
	literalTerms := make([]string, 0)
	switch mode {
	case "all":
		mapping := i.index.Mapping()
		analyzerName := mapping.AnalyzerNameForPath("content")
		analyzer := mapping.AnalyzerNamed(analyzerName)
		if analyzer == nil {
			return nil, fmt.Errorf("no analyzer named %q registered", analyzerName)
		}
		terms := make([]querypkg.Query, 0)
		searchTerms = nil
		for _, term := range strings.Fields(strings.ToLower(q)) {
			// Stopwords must not turn an otherwise valid conjunction into MatchNone.
			if len(analyzer.Analyze([]byte(term))) == 0 {
				continue
			}
			searchTerms = append(searchTerms, term)
			if strings.ContainsFunc(term, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				literalTerms = append(literalTerms, term)
			}
			terms = append(terms, metadataMatch(term, true))
		}
		query = bleve.NewConjunctionQuery(terms...)
	case "exact":
		query = metadataMatch(q, true)
		if strings.ContainsFunc(q, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			literalTerms = append(literalTerms, strings.ToLower(q))
		}
	case "path":
		match := bleve.NewMatchPhraseQuery(strings.Trim(strings.TrimSpace(q), "/"))
		match.SetField("path_search")
		query = match
	default: // any
		query = metadataMatch(q, false)
	}
	if prefix != "" {
		prefixQuery := bleve.NewPrefixQuery(prefix)
		prefixQuery.SetField("path")
		conjunction := bleve.NewConjunctionQuery(query, prefixQuery)
		query = conjunction
	}
	req := bleve.NewSearchRequest(query)
	req.Size = limit
	req.Fields = []string{"path", "section_id", "heading", "start", "end", "revision", "modified", "content", "title", "aliases", "tags"}
	out := []SearchResult{}
	seen := map[string]struct{}{}
	for len(out) < limit {
		i.mu.Lock()
		res, err := i.index.Search(req)
		i.mu.Unlock()
		if err != nil {
			return nil, err
		}
		for _, h := range res.Hits {
			if len(out) >= limit {
				break
			}
			p, _ := h.Fields["path"].(string)
			if _, ok := seen[p]; ok {
				continue
			}
			c, _ := h.Fields["content"].(string)
			heading, _ := h.Fields["heading"].(string)
			lower := strings.ToLower(c)
			lowerHeading := strings.ToLower(heading)
			values := map[string][]string{"content": {c}, "heading": {heading}}
			for _, field := range []string{"title", "aliases", "tags"} {
				values[field] = storedStrings(h.Fields[field])
			}
			matchedFields := []string{}
			for _, field := range []string{"title", "aliases", "tags", "heading", "content"} {
				for _, value := range values[field] {
					if strings.Contains(strings.ToLower(value), strings.ToLower(q)) {
						matchedFields = append(matchedFields, field)
						break
					}
				}
			}
			valid := true
			for _, term := range literalTerms {
				found := strings.Contains(lower, term) || strings.Contains(lowerHeading, term)
				for _, field := range []string{"title", "aliases", "tags"} {
					for _, value := range values[field] {
						found = found || strings.Contains(strings.ToLower(value), term)
					}
				}
				if !found {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			seen[p] = struct{}{}
			// Center the preview on a searchable term, skipping ignored stopwords.
			for _, term := range searchTerms {
				if pos := strings.Index(lower, term); pos >= 0 {
					// Convert through runes because case folding may change byte lengths.
					start := len([]rune(lower[:pos])) - 20
					if start > 0 {
						c = string([]rune(c)[start:])
					}
					break
				}
			}
			if len([]rune(c)) > 80 {
				c = string([]rune(c)[:80])
			}
			r, _ := h.Fields["revision"].(string)
			sectionID, _ := h.Fields["section_id"].(string)
			start, _ := h.Fields["start"].(float64)
			end, _ := h.Fields["end"].(float64)
			var modified time.Time
			switch value := h.Fields["modified"].(type) {
			case time.Time:
				modified = value
			case string:
				modified, _ = time.Parse(time.RFC3339Nano, value)
			}
			result := SearchResult{MatchedFields: matchedFields, Path: p, SectionID: sectionID, Heading: heading, Start: int(start), End: int(end), Snippet: c, Score: h.Score, Revision: r, Modified: modified}
			if accept == nil || accept(result) {
				out = append(out, result)
			}
		}

		if len(out) >= limit || len(res.Hits) < req.Size {
			break
		}
		req.From += len(res.Hits)
	}
	return out, nil
}

// Query each value-bearing field separately; Chinese literal validation below
// prevents phrase matches from joining separate array entries.
func metadataMatch(text string, phrase bool) querypkg.Query {
	queries := make([]querypkg.Query, 0, 5)
	for n, field := range []string{"title", "aliases", "tags", "heading", "content"} {
		boost := float64([]int{6, 5, 3, 4, 1}[n])
		if phrase {
			q := bleve.NewMatchPhraseQuery(text)
			q.SetField(field)
			q.SetBoost(boost)
			queries = append(queries, q)
		} else {
			q := bleve.NewMatchQuery(text)
			q.SetField(field)
			q.SetBoost(boost)
			queries = append(queries, q)
		}
	}
	return bleve.NewDisjunctionQuery(queries...)
}
func storedStrings(value interface{}) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func revisionKey(id string) string {
	if id == "" {
		return ""
	}
	return revision([]byte(id))
}
