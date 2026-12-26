package docs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/errs"
	"github.com/alist-org/alist/v3/internal/fs"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
	"github.com/alist-org/alist/v3/pkg/http_range"
	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"
)

var ErrConflict = errors.New("document revision conflict")

// ErrIndexUpdate means the requested storage edit committed, but indexing failed.
var ErrIndexUpdate = errors.New("document edit saved but index update failed")

type ConflictError struct{ ActualRevision string }

func (e *ConflictError) Error() string { return ErrConflict.Error() }

type ReadResult struct {
	Content    string `json:"content"`
	Revision   string `json:"revision"`
	Size       int64  `json:"size"`
	Truncated  bool   `json:"truncated"`
	NextOffset int64  `json:"next_offset,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type readCursor struct {
	Path     string `json:"p"`
	Revision string `json:"r"`
	Offset   int64  `json:"o"`
}
type HistoryResult struct {
	Revision string `json:"revision"`
	Action   string `json:"action"`
	Content  string `json:"content,omitempty"`
}
type DocumentInfo struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}
type ListResult struct {
	Items      []DocumentInfo `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
}
type SectionResult struct {
	Path     string  `json:"path"`
	Revision string  `json:"revision"`
	Chunks   []Chunk `json:"chunks"`
}
type IndexStatus struct {
	Generation  string    `json:"generation"`
	Running     bool      `json:"running"`
	Documents   int       `json:"documents"`
	Chunks      int       `json:"chunks"`
	Scanned     int       `json:"scanned"`
	Normalized  int       `json:"normalized"`
	Failed      int       `json:"failed"`
	LastSuccess time.Time `json:"last_success,omitempty"`
}
type OutlineResult struct {
	Path     string           `json:"path"`
	Revision string           `json:"revision"`
	Sections []OutlineSection `json:"sections"`
}
type OutlineSection struct {
	ID      string `json:"section_id"`
	Heading string `json:"heading,omitempty"`
	Ordinal int    `json:"ordinal"`
	Chars   int    `json:"chars"`
}
type ContextResult struct {
	Content string         `json:"content"`
	Results []SearchResult `json:"results"`
}
type QueryResult struct {
	Results         []SearchResult `json:"results"`
	Context         string         `json:"context,omitempty"`
	RecommendedNext string         `json:"recommended_next"`
}
type DiffResult struct {
	FromRevision string `json:"from_revision"`
	Revision     string `json:"revision"`
	Patch        string `json:"patch"`
}
type BatchEdit struct {
	Kind             string `json:"kind"`
	Path             string `json:"path"`
	ExpectedRevision string `json:"expected_revision"`
	OldText          string `json:"old_text,omitempty"`
	NewText          string `json:"new_text,omitempty"`
	SectionID        string `json:"section_id,omitempty"`
	Content          string `json:"content,omitempty"`
	Anchor           string `json:"anchor,omitempty"`
	Patch            string `json:"patch,omitempty"`
}
type BatchResult struct {
	Completed []string          `json:"completed"`
	Revisions map[string]string `json:"revisions"`
}

type Service struct {
	config             conf.MCPConfig
	index              *Index
	statusMu           sync.RWMutex
	status             IndexStatus
	maintenancePending bool
	maintenanceCancel  context.CancelFunc
	maintenanceDone    chan struct{}
	maintenanceWorkMu  sync.RWMutex
	closed             bool
}

// Shared across service handles and runtime reloads in this process.
var documentWriteMu = semaphore.NewWeighted(1)

// Serialize full scans across runtime reloads, without locking normal requests.
var maintenanceSlot = make(chan struct{}, 1)

type canonicalDocument struct {
	content    []byte
	size       int64
	normalized bool
}

func New(config conf.MCPConfig) (*Service, error) {
	config = config.WithDefaults()
	if err := config.ValidateTuning(); err != nil {
		return nil, err
	}
	if config.DocsRoot == "" {
		return nil, fmt.Errorf("mcp docs_root is required")
	}
	idx, err := OpenIndex(config.IndexDir)
	if err != nil {
		return nil, err
	}
	return &Service{config: config, index: idx}, nil
}
func (s *Service) Close() error {
	s.statusMu.Lock()
	s.closed = true
	if s.maintenanceCancel != nil {
		s.maintenanceCancel()
	}
	done := s.maintenanceDone
	s.statusMu.Unlock()
	if done != nil {
		<-done
	}
	s.maintenanceWorkMu.Lock()
	defer s.maintenanceWorkMu.Unlock()
	if s.index == nil {
		return nil
	}
	return s.index.Close()
}
func revision(b []byte) string                       { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func (s *Service) fullPath(p string) (string, error) { return ResolvePath(s.config.DocsRoot, p) }

func (s *Service) readBytes(ctx context.Context, full string, offset, limit int64) ([]byte, int64, bool, error) {
	obj, err := fs.Get(ctx, full, &fs.GetArgs{NoLog: true})
	if err != nil {
		return nil, 0, false, err
	}
	if obj.IsDir() {
		return nil, 0, false, fmt.Errorf("document path is a directory")
	}
	if offset < 0 || limit < 0 {
		return nil, 0, false, fmt.Errorf("invalid offset or limit")
	}
	if limit == 0 || limit > s.config.MaxReadBytes {
		limit = s.config.MaxReadBytes
	}
	link, _, err := fs.Link(ctx, full, model.LinkArgs{})
	if err != nil {
		return nil, 0, false, err
	}
	var r io.Reader
	var closeFn func() error
	if link.MFile != nil {
		if _, err = link.MFile.Seek(offset, io.SeekStart); err == nil {
			r = link.MFile
			closeFn = link.MFile.Close
		}
	} else {
		rrc := link.RangeReadCloser
		if rrc == nil {
			rrc, err = stream.GetRangeReadCloserFromLink(obj.GetSize(), link)
		}
		if err == nil {
			var rc io.ReadCloser
			rc, err = rrc.RangeRead(ctx, http_range.Range{Start: offset, Length: limit + 1})
			if err == nil {
				r = rc
				closeFn = func() error { _ = rc.Close(); return rrc.Close() }
			}
		}
	}
	if err != nil {
		return nil, 0, false, err
	}
	if closeFn != nil {
		defer closeFn()
	}
	if r == nil {
		return nil, 0, false, fmt.Errorf("storage does not provide readable link")
	}
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, 0, false, err
	}
	truncated := int64(len(b)) > limit
	if truncated {
		b = b[:limit]
	}
	return b, obj.GetSize(), truncated, nil
}

func (s *Service) Read(ctx context.Context, p string, offset, limit int64) (ReadResult, error) {
	return s.ReadWithRevision(ctx, p, offset, limit, true)
}
func (s *Service) ReadWithRevision(ctx context.Context, p string, offset, limit int64, includeRevision bool) (ReadResult, error) {
	if err := documentWriteMu.Acquire(ctx, 1); err != nil {
		return ReadResult{}, err
	}
	defer documentWriteMu.Release(1)
	return s.readWithRevision(ctx, p, offset, limit, includeRevision)
}

// readWithRevision requires documentWriteMu because encoding normalization can write.
func (s *Service) readWithRevision(ctx context.Context, p string, offset, limit int64, includeRevision bool) (ReadResult, error) {
	full, err := s.fullPath(p)
	if err != nil {
		return ReadResult{}, err
	}
	doc, err := s.loadCanonicalLocked(ctx, p, full)
	if err != nil {
		return ReadResult{}, err
	}
	page, next, truncated, err := paginateUTF8(doc.content, offset, limit, s.config.MaxReadBytes)
	if err != nil {
		return ReadResult{}, err
	}
	result := ReadResult{Content: string(page), Size: doc.size, Truncated: truncated}
	if truncated {
		result.NextOffset = next
	}
	if includeRevision {
		result.Revision = revision(doc.content)
	}
	return result, nil
}

func (s *Service) ReadWithCursor(ctx context.Context, p, cursor string, limit int64) (ReadResult, error) {
	offset := int64(0)
	var cursorRevision string
	if cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return ReadResult{}, fmt.Errorf("invalid_document_cursor: restart reading from the beginning")
		}
		var state readCursor
		if err = json.Unmarshal(decoded, &state); err != nil || state.Path == "" || state.Revision == "" || state.Offset < 0 {
			return ReadResult{}, fmt.Errorf("invalid_document_cursor: restart reading from the beginning")
		}
		if state.Path != p {
			return ReadResult{}, fmt.Errorf("document_cursor_path_mismatch: cursor belongs to a different path; restart reading from the beginning")
		}
		offset, cursorRevision = state.Offset, state.Revision
	}

	result, err := s.ReadWithRevision(ctx, p, offset, limit, true)
	if err != nil {
		if cursor != "" {
			return ReadResult{}, fmt.Errorf("invalid_document_cursor: restart reading from the beginning: %w", err)
		}
		return ReadResult{}, err
	}
	if cursorRevision != "" && result.Revision != cursorRevision {
		return ReadResult{}, fmt.Errorf("document_cursor_expired: document changed; restart reading from the beginning")
	}
	if result.Truncated {
		state, err := json.Marshal(readCursor{Path: p, Revision: result.Revision, Offset: result.NextOffset})
		if err != nil {
			return ReadResult{}, err
		}
		result.NextCursor = base64.RawURLEncoding.EncodeToString(state)
	}
	return result, nil
}

func (s *Service) loadCanonical(ctx context.Context, p, full string) (canonicalDocument, error) {
	if err := documentWriteMu.Acquire(ctx, 1); err != nil {
		return canonicalDocument{}, err
	}
	defer documentWriteMu.Release(1)
	return s.loadCanonicalLocked(ctx, p, full)
}

// loadCanonicalLocked requires documentWriteMu.
func (s *Service) loadCanonicalLocked(ctx context.Context, p, full string) (canonicalDocument, error) {
	raw, _, truncated, err := s.readBytes(ctx, full, 0, 0)
	if err != nil {
		return canonicalDocument{}, err
	}
	if truncated {
		return canonicalDocument{}, fmt.Errorf("document exceeds maximum readable size")
	}
	content, changed, err := normalizeMarkdownEncoding(raw)
	if err != nil {
		return canonicalDocument{}, err
	}
	if changed {
		if int64(len(content)) > s.config.MaxReadBytes {
			return canonicalDocument{}, fmt.Errorf("normalized document exceeds maximum readable size")
		}
		if err := s.record(p, revision(raw), "normalize", raw); err != nil {
			return canonicalDocument{}, err
		}
		file := &stream.FileStream{Obj: &model.Object{Name: path.Base(full), Size: int64(len(content))}, Reader: bytes.NewReader(content), Mimetype: "text/markdown"}
		if err := fs.PutDirectly(ctx, path.Dir(full), file); err != nil {
			return canonicalDocument{}, err
		}
		if err := s.index.Upsert(p, string(content), revision(content), s.config.ChunkChars); err != nil {
			return canonicalDocument{}, err
		}
	}
	return canonicalDocument{content: content, size: int64(len(content)), normalized: changed}, nil
}

func paginateUTF8(content []byte, offset, limit, max int64) ([]byte, int64, bool, error) {
	if offset < 0 || limit < 0 || offset > int64(len(content)) {
		return nil, 0, false, fmt.Errorf("invalid_document_offset: offset must be within 0..%d and limit must be non-negative", len(content))
	}
	for offset > 0 && offset < int64(len(content)) && !utf8.RuneStart(content[offset]) {
		offset--
	}
	if limit == 0 || limit > max {
		limit = max
	}
	end := offset + limit
	if end >= int64(len(content)) {
		return content[offset:], int64(len(content)), false, nil
	}
	for end > offset && !utf8.RuneStart(content[end]) {
		end--
	}
	if end == offset {
		_, size := utf8.DecodeRune(content[offset:])
		end += int64(size)
	}
	return content[offset:end], end, end < int64(len(content)), nil
}

// RefreshIndex synchronizes only the supplied document paths with storage.
// It is used when an in-flight request edits through a retired index layout.
func (s *Service) RefreshIndex(ctx context.Context, paths ...string) error {
	s.maintenanceWorkMu.RLock()
	defer s.maintenanceWorkMu.RUnlock()
	s.statusMu.RLock()
	closed := s.closed
	s.statusMu.RUnlock()
	if closed {
		return fmt.Errorf("document service is closed")
	}
	if err := documentWriteMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer documentWriteMu.Release(1)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		full, err := s.fullPath(p)
		if err != nil {
			return err
		}
		read, err := s.loadCanonicalLocked(ctx, p, full)
		if errs.IsObjectNotFound(err) {
			err = s.index.Delete(p)
		} else if err == nil {
			err = s.index.Upsert(p, string(read.content), revision(read.content), s.config.ChunkChars)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Update(ctx context.Context, p, content string, expected *string) (string, error) {
	if err := documentWriteMu.Acquire(ctx, 1); err != nil {
		return "", err
	}
	defer documentWriteMu.Release(1)
	full, err := s.fullPath(p)
	if err != nil {
		return "", err
	}
	if int64(len(content)) > s.config.MaxWriteBytes || !utf8.ValidString(content) {
		return "", fmt.Errorf("invalid document content")
	}
	canonical, _, err := normalizeMarkdownEncoding([]byte(content))
	if err != nil {
		return "", err
	}
	content = string(canonical)
	var before []byte
	exists := false
	old, err := s.readWithRevision(ctx, p, 0, 0, true)
	if err == nil {
		exists = true
		before = []byte(old.Content)
		if expected == nil || *expected != old.Revision {
			return "", &ConflictError{ActualRevision: old.Revision}
		}
	} else if !errs.IsObjectNotFound(err) {
		return "", err
	} else if expected != nil {
		return "", &ConflictError{}
	}
	if exists {
		// Persist the captured revision before replacing the only stored copy.
		if err := s.record(p, old.Revision, "update", before); err != nil {
			return "", err
		}
	}
	file := &stream.FileStream{Obj: &model.Object{Name: path.Base(full), Size: int64(len(content))}, Reader: strings.NewReader(content), Mimetype: "text/plain"}
	if err := fs.PutDirectly(ctx, path.Dir(full), file); err != nil {
		return "", err
	}
	next := revision([]byte(content))
	if err := s.index.Upsert(p, content, next, s.config.ChunkChars); err != nil {
		return next, fmt.Errorf("%w: %w", ErrIndexUpdate, err)
	}
	return next, nil
}

// Replace changes exactly one occurrence, so callers only send the local edit.
func (s *Service) Replace(ctx context.Context, p, oldText, newText, expected string) (string, error) {
	if oldText == "" {
		return "", fmt.Errorf("old_text is required")
	}
	current, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return "", err
	}
	if current.Revision != expected {
		return "", &ConflictError{ActualRevision: current.Revision}
	}
	if strings.Count(current.Content, oldText) != 1 {
		return "", fmt.Errorf("old_text must occur exactly once")
	}
	next := strings.Replace(current.Content, oldText, newText, 1)
	return s.Update(ctx, p, next, &expected)
}
func (s *Service) Outline(ctx context.Context, p string) (OutlineResult, error) {
	read, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return OutlineResult{}, err
	}
	chunks := ChunkMarkdown(read.Content, s.config.ChunkChars)
	sections := make([]OutlineSection, 0, len(chunks))
	for _, chunk := range chunks {
		sections = append(sections, OutlineSection{ID: chunk.ID, Heading: chunk.Heading, Ordinal: chunk.Ordinal, Chars: len([]rune(chunk.Content))})
	}
	return OutlineResult{Path: p, Revision: read.Revision, Sections: sections}, nil
}
func (s *Service) Append(ctx context.Context, p, sectionID, content, expected string) (string, error) {
	current, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return "", err
	}
	if current.Revision != expected {
		return "", &ConflictError{ActualRevision: current.Revision}
	}
	if sectionID == "" {
		separator := "\n"
		if current.Content == "" || strings.HasSuffix(current.Content, "\n") {
			separator = ""
		}
		return s.Update(ctx, p, current.Content+separator+content, &expected)
	}
	for _, chunk := range ChunkMarkdown(current.Content, s.config.ChunkChars) {
		if chunk.ID == sectionID {
			next := current.Content[:chunk.End] + "\n" + content + current.Content[chunk.End:]
			return s.Update(ctx, p, next, &expected)
		}
	}
	return "", fmt.Errorf("document_section_not_found: section %q not found; provide a section_id from docs_read outline or omit section_id to append at document end", sectionID)
}
func (s *Service) InsertAfter(ctx context.Context, p, anchor, content, expected string) (string, error) {
	if anchor == "" {
		return "", fmt.Errorf("anchor is required")
	}
	current, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return "", err
	}
	if current.Revision != expected {
		return "", &ConflictError{ActualRevision: current.Revision}
	}
	if strings.Count(current.Content, anchor) != 1 {
		return "", fmt.Errorf("anchor must occur exactly once")
	}
	next := strings.Replace(current.Content, anchor, anchor+content, 1)
	return s.Update(ctx, p, next, &expected)
}

func (s *Service) UpdateSection(ctx context.Context, p, sectionID, content, expected string) (string, error) {
	current, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return "", err
	}
	if current.Revision != expected {
		return "", &ConflictError{ActualRevision: current.Revision}
	}
	for _, chunk := range ChunkMarkdown(current.Content, s.config.ChunkChars) {
		if chunk.ID != sectionID {
			continue
		}
		next := current.Content[:chunk.Start] + content + current.Content[chunk.End:]
		return s.Update(ctx, p, next, &expected)
	}
	return "", fmt.Errorf("document_section_not_found: section %q not found in current layout; refresh section_id with docs_read outline", sectionID)
}

// Patch applies a restricted unified diff to one Markdown document. File header
// lines are ignored; every hunk must match exactly once in the current content.
func (s *Service) Patch(ctx context.Context, p, patch, expected string) (string, error) {
	current, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return "", err
	}
	if current.Revision != expected {
		return "", &ConflictError{ActualRevision: current.Revision}
	}
	next, err := applyUnifiedPatch(current.Content, patch)
	if err != nil {
		return "", err
	}
	return s.Update(ctx, p, next, &expected)
}

var insertionHunk = regexp.MustCompile(`^@@ -[0-9]+,0 \+([0-9]+)(?:,([0-9]+))? @@(?: .*)?$`)
var numberedHunk = regexp.MustCompile(`^@@ -[0-9]+(?:,([0-9]+))? \+[0-9]+(?:,([0-9]+))? @@(?: .*)?$`)

func applyUnifiedPatch(content, patch string) (string, error) {
	var oldLines, newLines []string
	insertLine, insertCount := -1, -1
	numbered := false
	oldCount, newCount := -1, -1
	inHunk := false
	apply := func() error {
		if numbered && (len(oldLines) != oldCount || len(newLines) != newCount) {
			return fmt.Errorf("patch hunk line counts do not match header")
		}
		if len(oldLines) == 0 {
			if len(newLines) == 0 && insertCount <= 0 {
				return nil
			}
			if insertLine < 0 || len(newLines) != insertCount {
				return fmt.Errorf("insertion-only patch requires a numbered hunk with matching line count")
			}
			lines := strings.SplitAfter(content, "\n")
			if lines[len(lines)-1] == "" {
				lines = lines[:len(lines)-1]
			}
			if insertLine > len(lines) {
				return fmt.Errorf("patch insertion line is outside the document")
			}
			before := strings.Join(lines[:insertLine], "")
			if before != "" && !strings.HasSuffix(before, "\n") {
				return fmt.Errorf("patch insertion after an unterminated line requires context")
			}
			content = before + strings.Join(newLines, "\n") + "\n" + strings.Join(lines[insertLine:], "")
			oldLines, newLines = nil, nil
			return nil
		}
		old, next := strings.Join(oldLines, "\n"), strings.Join(newLines, "\n")
		matches := regexp.MustCompile("(?m)^"+regexp.QuoteMeta(old)+"$").FindAllStringIndex(content, 2)
		if len(matches) != 1 {
			return fmt.Errorf("patch hunk must match exactly once on complete lines")
		}
		start, end := matches[0][0], matches[0][1]
		if numbered && len(newLines) == 0 && end < len(content) && content[end] == '\n' {
			end++
		}
		content = content[:start] + next + content[end:]
		oldLines, newLines = nil, nil
		return nil
	}
	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "@@") {
			if err := apply(); err != nil {
				return "", err
			}
			inHunk = true
			insertLine, insertCount = -1, -1
			numbered = numberedHunk.MatchString(line)
			if match := numberedHunk.FindStringSubmatch(line); match != nil {
				oldCount, newCount = 1, 1
				for i, count := range match[1:] {
					if count == "" {
						continue
					}
					n, err := strconv.Atoi(count)
					if err != nil {
						return "", fmt.Errorf("invalid patch hunk count")
					}
					if i == 0 {
						oldCount = n
					} else {
						newCount = n
					}
				}
			}
			if match := insertionHunk.FindStringSubmatch(line); match != nil {
				number, err := strconv.Atoi(match[1])
				if err != nil || number < 1 {
					return "", fmt.Errorf("invalid patch insertion line")
				}
				insertLine, insertCount = number-1, 1
				if match[2] != "" {
					insertCount, err = strconv.Atoi(match[2])
					if err != nil {
						return "", fmt.Errorf("invalid patch insertion count")
					}
				}
			}
			continue
		}
		if line == "" || !inHunk && (strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++")) {
			continue
		}
		switch line[0] {
		case ' ':
			oldLines = append(oldLines, line[1:])
			newLines = append(newLines, line[1:])
		case '-':
			oldLines = append(oldLines, line[1:])
		case '+':
			newLines = append(newLines, line[1:])
		default:
			return "", fmt.Errorf("invalid unified diff line")
		}
	}
	if err := apply(); err != nil {
		return "", err
	}
	return content, nil
}
func (s *Service) Delete(ctx context.Context, p string, expected string) error {
	if err := documentWriteMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer documentWriteMu.Release(1)
	old, err := s.readWithRevision(ctx, p, 0, 0, true)
	if err != nil {
		return err
	}
	if old.Revision != expected {
		return &ConflictError{ActualRevision: old.Revision}
	}
	full, _ := s.fullPath(p)
	if err := s.record(p, old.Revision, "delete", []byte(old.Content)); err != nil {
		return err
	}
	if err = fs.Remove(ctx, full); err != nil {
		return err
	}
	if err := s.index.Delete(p); err != nil {
		return fmt.Errorf("%w: %w", ErrIndexUpdate, err)
	}
	return nil
}
func (s *Service) Move(ctx context.Context, from, to, expected string) error {
	if err := documentWriteMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer documentWriteMu.Release(1)
	old, err := s.readWithRevision(ctx, from, 0, 0, true)
	if err != nil {
		return err
	}
	if old.Revision != expected {
		return &ConflictError{ActualRevision: old.Revision}
	}
	src, _ := s.fullPath(from)
	dst, err := s.fullPath(to)
	if err != nil {
		return err
	}
	if src == dst {
		return nil
	}
	intermediate := path.Join(path.Dir(dst), path.Base(src))
	checks := []string{dst}
	if intermediate != src && intermediate != dst {
		checks = append(checks, intermediate)
	}
	for _, candidate := range checks {
		if _, err := fs.Get(ctx, candidate, &fs.GetArgs{NoLog: true}); err == nil {
			return fmt.Errorf("document move conflict: %s already exists; choose a different name or directory", path.Base(candidate))
		} else if !errs.IsObjectNotFound(err) {
			return err
		}
	}
	if path.Dir(src) != path.Dir(dst) {
		if err = fs.Move(ctx, src, path.Dir(dst)); err != nil {
			return err
		}
		src = intermediate
	}
	if src != dst {
		if err = fs.Rename(ctx, src, path.Base(dst)); err != nil {
			return err
		}
	}
	if err := errors.Join(s.index.Delete(from), s.index.Upsert(to, old.Content, old.Revision, s.config.ChunkChars)); err != nil {
		return fmt.Errorf("%w: %w", ErrIndexUpdate, err)
	}
	return nil
}
func (s *Service) record(p, rev, action string, before []byte) error {
	full, err := s.fullPath(p)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(before)
	_ = w.Close()
	return db.CreateDocsHistory(&model.DocsHistory{Path: full, Revision: rev, Action: action, Snapshot: b.Bytes()}, s.config.HistoryLimit)
}
func (s *Service) History(p, rev string, includeContent bool) ([]HistoryResult, error) {
	full, err := s.fullPath(p)
	if err != nil {
		return nil, err
	}
	items, err := db.ListDocsHistory(full)
	if err != nil {
		return nil, err
	}
	out := make([]HistoryResult, 0, len(items))
	for _, it := range items {
		if rev != "" && it.Revision != rev {
			continue
		}
		r := HistoryResult{Revision: it.Revision, Action: it.Action}
		if includeContent {
			z, e := gzip.NewReader(bytes.NewReader(it.Snapshot))
			if e != nil {
				return nil, e
			}
			b, e := io.ReadAll(z)
			_ = z.Close()
			if e != nil {
				return nil, e
			}
			content, _, e := normalizeMarkdownEncoding(b)
			if e != nil {
				return nil, e
			}
			r.Content = string(content)
		}
		out = append(out, r)
	}
	return out, nil
}
func (s *Service) Diff(ctx context.Context, p, fromRevision string) (DiffResult, error) {
	history, err := s.History(p, fromRevision, true)
	if err != nil {
		return DiffResult{}, err
	}
	if len(history) != 1 {
		return DiffResult{}, fmt.Errorf("historical revision not found")
	}
	current, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return DiffResult{}, err
	}
	if history[0].Content == current.Content {
		return DiffResult{FromRevision: fromRevision, Revision: current.Revision}, nil
	}
	return DiffResult{FromRevision: fromRevision, Revision: current.Revision, Patch: "--- previous\n+++ current\n@@\n-" + strings.ReplaceAll(history[0].Content, "\n", "\n-") + "\n+" + strings.ReplaceAll(current.Content, "\n", "\n+")}, nil
}
func (s *Service) BatchEdit(ctx context.Context, edits []BatchEdit) (BatchResult, error) {
	if len(edits) == 0 || len(edits) > 20 {
		return BatchResult{}, fmt.Errorf("batch must contain 1 to 20 edits")
	}
	seen := map[string]bool{}
	for _, edit := range edits {
		if seen[edit.Path] {
			return BatchResult{}, fmt.Errorf("only one edit per document is allowed")
		}
		seen[edit.Path] = true
		current, err := s.Read(ctx, edit.Path, 0, 0)
		if err != nil {
			return BatchResult{}, err
		}
		if current.Revision != edit.ExpectedRevision {
			return BatchResult{}, &ConflictError{ActualRevision: current.Revision}
		}
	}
	result := BatchResult{Revisions: map[string]string{}}
	for _, edit := range edits {
		var rev string
		var err error
		switch edit.Kind {
		case "replace":
			rev, err = s.Replace(ctx, edit.Path, edit.OldText, edit.NewText, edit.ExpectedRevision)
		case "append":
			rev, err = s.Append(ctx, edit.Path, edit.SectionID, edit.Content, edit.ExpectedRevision)
		case "section_update":
			rev, err = s.UpdateSection(ctx, edit.Path, edit.SectionID, edit.Content, edit.ExpectedRevision)
		case "insert_after":
			rev, err = s.InsertAfter(ctx, edit.Path, edit.Anchor, edit.Content, edit.ExpectedRevision)
		case "patch":
			rev, err = s.Patch(ctx, edit.Path, edit.Patch, edit.ExpectedRevision)
		default:
			return result, fmt.Errorf("unsupported batch edit kind")
		}
		if err != nil {
			return result, err
		}
		result.Completed = append(result.Completed, edit.Path)
		result.Revisions[edit.Path] = rev
	}
	return result, nil
}

func (s *Service) Search(query, prefix string, limit int) ([]SearchResult, error) {
	return s.SearchMode(query, prefix, "smart", limit)
}
func (s *Service) SearchMode(query, prefix, mode string, limit int) ([]SearchResult, error) {
	return s.searchMode(query, prefix, mode, limit, nil)
}

func (s *Service) searchMode(query, prefix, mode string, limit int, accept func(SearchResult) bool) ([]SearchResult, error) {
	if mode == "" {
		mode = "all"
	}
	if mode == "smart" {
		mode = "any"
	}
	if mode != "all" && mode != "any" && mode != "exact" && mode != "path" {
		return nil, fmt.Errorf("invalid match_mode %q: expected one of all, any, exact, path", mode)
	}
	if limit < 1 {
		limit = s.config.DefaultSearchLimit
	}
	return s.index.search(query, prefix, mode, limit, accept)
}
func (s *Service) Query(query, prefix, mode string, limit, budget int) (QueryResult, error) {
	return s.QueryContext(context.Background(), query, prefix, mode, limit, budget)
}

func (s *Service) QueryContext(ctx context.Context, query, prefix, mode string, limit, budget int) (QueryResult, error) {
	if err := ctx.Err(); err != nil {
		return QueryResult{}, err
	}
	if budget <= 0 || budget > 4000 {
		budget = s.config.QueryBudgetChars
	}
	validateLiveResult := func(result SearchResult) bool {
		current, err := s.Read(ctx, result.Path, 0, 0)
		return err == nil && current.Revision == result.Revision
	}
	results, err := s.searchMode(query, prefix, mode, limit, validateLiveResult)
	if ctx.Err() != nil {
		return QueryResult{}, ctx.Err()
	}
	if err != nil {
		return QueryResult{}, err
	}
	fellBackToAny := false
	if len(results) == 0 && mode == "" {
		results, err = s.searchMode(query, prefix, "any", limit, validateLiveResult)
		if ctx.Err() != nil {
			return QueryResult{}, ctx.Err()
		}
		if err != nil {
			return QueryResult{}, err
		}
		fellBackToAny = len(results) > 0
	}
	for n := range results {
		results[n].MatchType = "strict"
		if fellBackToAny || mode == "any" || mode == "smart" {
			results[n].MatchType = "partial"
		}
	}
	parts, used := make([]string, 0, len(results)), 0
	for _, result := range results {
		if len(parts) > 0 {
			used += 2
		} // Include the joining newlines in the budget.
		if used >= budget {
			break
		}
		part := result.Path + "#" + result.SectionID + "\n" + result.Snippet
		r := []rune(part)
		if used+len(r) > budget {
			r = r[:budget-used]
		}
		if len(r) == 0 {
			break
		}
		parts, used = append(parts, string(r)), used+len(r)
	}
	next := "Results include compact context. Use docs_read with path and section_id only when more detail is needed."
	if fellBackToAny {
		next = "No full-term match was found; results use partial-term matching. Refine the query or set match_mode=all for strict matching."
	} else if len(results) == 0 {
		next = "No documents matched. Refine the search terms"
		if mode != "any" && mode != "smart" && mode != "" {
			next += ", try match_mode=any"
		}
		if prefix != "" {
			next += ", remove path_prefix"
		}
		next += ", or call docs_list with an empty path_prefix to discover available documents."
	}
	return QueryResult{Results: results, Context: strings.Join(parts, "\n\n"), RecommendedNext: next}, nil
}
func (s *Service) Context(query, prefix string, budget int) (ContextResult, error) {
	if budget <= 0 {
		budget = s.config.QueryBudgetChars
	}
	if budget > 4000 {
		budget = 4000
	}
	results, err := s.Search(query, prefix, 5)
	if err != nil {
		return ContextResult{}, err
	}
	var parts []string
	used := 0
	for _, result := range results {
		text := result.Snippet
		runes := []rune(text)
		if used+len(runes) > budget {
			runes = runes[:budget-used]
		}
		if len(runes) == 0 {
			break
		}
		parts = append(parts, string(runes))
		used += len(runes)
		if used >= budget {
			break
		}
	}
	return ContextResult{Content: strings.Join(parts, "\n\n"), Results: results}, nil
}

func (s *Service) ReadSection(ctx context.Context, p, sectionID string, adjacent int) (SectionResult, error) {
	if adjacent < 0 || adjacent > 5 {
		return SectionResult{}, fmt.Errorf("invalid adjacent chunk count")
	}
	read, err := s.Read(ctx, p, 0, 0)
	if err != nil {
		return SectionResult{}, err
	}
	chunks := ChunkMarkdown(read.Content, s.config.ChunkChars)
	for i, chunk := range chunks {
		if chunk.ID != sectionID {
			continue
		}
		start, end := i-adjacent, i+adjacent+1
		if start < 0 {
			start = 0
		}
		if end > len(chunks) {
			end = len(chunks)
		}
		return SectionResult{Path: p, Revision: read.Revision, Chunks: chunks[start:end]}, nil
	}
	return SectionResult{}, fmt.Errorf("document section not found")
}

func (s *Service) Status() IndexStatus {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.status
}
func (s *Service) RebuildAsync(ctx context.Context) (string, error) {
	s.statusMu.Lock()
	if s.closed {
		s.statusMu.Unlock()
		return "", fmt.Errorf("document service is closed")
	}
	if s.status.Running {
		s.maintenancePending = true
		generation := s.status.Generation
		s.statusMu.Unlock()
		return generation, nil
	}
	generation := uuid.NewString()
	s.status = IndexStatus{Generation: generation, Running: true}
	ctx, cancel := context.WithCancel(ctx)
	s.maintenanceCancel = cancel
	done := make(chan struct{})
	s.maintenanceDone = done
	s.statusMu.Unlock()
	go func() {
		defer cancel()
		for {
			maintenance, err := s.rebuild(ctx)
			status := IndexStatus{Generation: generation, Documents: maintenance.documents, Chunks: maintenance.chunks, Scanned: maintenance.scanned, Normalized: maintenance.normalized, Failed: maintenance.failed}
			if err == nil && status.Failed == 0 {
				status.LastSuccess = time.Now()
			} else if status.Failed == 0 {
				status.Failed = 1
			}
			s.statusMu.Lock()
			again := s.maintenancePending && !s.closed && ctx.Err() == nil
			s.maintenancePending = false
			status.Running = again
			s.status = status
			if !again {
				s.maintenanceCancel = nil
				s.maintenanceDone = nil
				close(done)
			}
			s.statusMu.Unlock()
			if !again {
				return
			}
		}
	}()
	return generation, nil
}

func (s *Service) List(ctx context.Context, prefix, cursor string, limit int) (ListResult, error) {
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	prefix = strings.Trim(path.Clean("/"+prefix), "/")
	if strings.HasPrefix(cursor, "/") || strings.Contains(cursor, "../") {
		return ListResult{}, fmt.Errorf("invalid document cursor")
	}
	items := make([]DocumentInfo, 0)
	root := strings.TrimSuffix(s.config.DocsRoot, "/")
	var walk func(string) error
	walk = func(full string) error {
		objs, err := fs.List(ctx, full, &fs.ListArgs{NoLog: true})
		if err != nil {
			return err
		}
		for _, obj := range objs {
			child := path.Join(full, obj.GetName())
			if obj.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			rel := strings.TrimPrefix(child, root+"/")
			if _, err := s.fullPath(rel); err != nil {
				continue
			}
			if prefix != "" && rel != prefix && !strings.HasPrefix(rel, prefix+"/") {
				continue
			}
			items = append(items, DocumentInfo{Path: rel, Size: obj.GetSize(), Modified: obj.ModTime()})
		}
		return nil
	}
	if err := walk(s.config.DocsRoot); err != nil {
		return ListResult{}, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	start := 0
	for start < len(items) && items[start].Path <= cursor {
		start++
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	result := ListResult{Items: items[start:end]}
	if end < len(items) {
		result.NextCursor = items[end-1].Path
	}
	return result, nil
}

// Rebuild indexes every eligible document below the configured root. Files larger
// than the configured read limit are intentionally skipped: they cannot be read
// through docs_read either, so indexing them would create inconsistent behavior.
type maintenanceStats struct {
	documents  int
	chunks     int
	scanned    int
	normalized int
	failed     int
}

func (s *Service) Rebuild(ctx context.Context) error {
	_, err := s.rebuild(ctx)
	return err
}

func (s *Service) rebuild(ctx context.Context) (maintenanceStats, error) {
	var stats maintenanceStats
	select {
	case maintenanceSlot <- struct{}{}:
		defer func() { <-maintenanceSlot }()
	case <-ctx.Done():
		return stats, ctx.Err()
	}
	s.maintenanceWorkMu.RLock()
	defer s.maintenanceWorkMu.RUnlock()
	s.statusMu.RLock()
	closed := s.closed
	s.statusMu.RUnlock()
	if closed {
		return stats, fmt.Errorf("document service is closed")
	}
	var walk func(string) error
	walk = func(full string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		objs, err := fs.List(ctx, full, &fs.ListArgs{NoLog: true, Refresh: true})
		if err != nil {
			return err
		}
		for _, obj := range objs {
			if err := ctx.Err(); err != nil {
				return err
			}
			child := path.Join(full, obj.GetName())
			if obj.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			rel := strings.TrimPrefix(child, strings.TrimSuffix(s.config.DocsRoot, "/")+"/")
			if _, err := s.fullPath(rel); err != nil || obj.GetSize() > s.config.MaxReadBytes {
				continue
			}
			stats.scanned++
			if err := documentWriteMu.Acquire(ctx, 1); err != nil {
				return err
			}
			read, err := s.loadCanonicalLocked(ctx, rel, child)
			if err != nil {
				documentWriteMu.Release(1)
				stats.failed++
				continue
			}
			if read.normalized {
				stats.normalized++
			}
			err = s.index.UpsertAt(rel, string(read.content), revision(read.content), obj.ModTime(), s.config.ChunkChars)
			documentWriteMu.Release(1)
			if err != nil {
				return err
			}
			stats.documents++
			stats.chunks += len(ChunkMarkdown(string(read.content), s.config.ChunkChars))
		}
		return nil
	}
	return stats, walk(s.config.DocsRoot)
}
