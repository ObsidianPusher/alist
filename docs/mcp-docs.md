# Embedded document MCP

Use **Management → Settings → MCP Documents** to configure the embedded MCP
service. Configuration is stored in AList's database, never in the application
configuration file. Choose a mounted folder as the document root, set limits
and history count, then save; the running MCP handler reloads immediately.

The **Default read size (bytes)** setting (`default_read_bytes`, initially 4096)
controls pages returned by `docs_read` when `limit` is omitted, including cursor
continuations. Explicit `limit` overrides it. Both remain capped by
`max_read_bytes`; section and outline reads are unchanged. Older configurations
without this setting retain the 4096-byte default.

The same page exposes these numeric settings with short inline explanations:

| Setting | Default | Accepted range / behavior |
| --- | --- | --- |
| `context_budget_chars` | 8000 characters | 1–16000; shared content budget for `docs_context` when `budget_chars` is omitted |
| `query_budget_chars` | 1600 characters | 1–4000; concatenated context for `docs_query(include_context=true)` when `budget_chars` is omitted |
| `chunk_chars` | 1200 characters | 1–16000; common chunk size for indexing, outlines, section reads/edits and related context |
| `default_search_limit` | 5 results | 1–10; `docs_query` result limit when `limit` is omitted |
| `maintenance_interval_minutes` | 60 minutes | Positive integer, at most 153722867; interval between automatic background scan triggers |

Explicit per-request budgets and search limits override the configured defaults
within their existing API bounds. Missing settings retain these defaults.
Numeric options reject zero, negatives, fractions and overflow.

Maintenance runs on startup and on the configured interval. `docs_edit` updates
only the edited document's index immediately; delete removes its entries, and
move synchronizes both source and destination. Edits do not trigger full scans.
Full scans are serialized
process-wide, including service hot reloads; triggers received during a scan
coalesce into one pending follow-up scan. Shutdown cancels and waits for background
maintenance before closing its index. Scans refresh directory listings and count
documents/chunks in the same traversal. Reads, searches and edits remain available
between per-document read/index operations; slow storage can delay other requests
while a document operation holds the shared document mutex.

Changing `chunk_chars` selects a separate index layout and starts an asynchronous
rebuild. Existing documents are reindexed automatically; content is not rewritten
just to change chunking. Results may be incomplete until rebuilding finishes.
Section IDs include the chunk size, so IDs from an old layout are rejected rather
than applied to different content. Treat IDs as opaque and re-query them after
changing this setting (and once after upgrading from legacy `section-N` IDs).
Successful edits from in-flight old requests also synchronize only affected paths
in the active index for the same document root. Retirement replays changed paths
to cover edits completed during replacement startup, without a full scan.
Configuration saves preserve existing tuning values when older clients omit
those fields; defaults apply only when no saved value exists.

The endpoint uses the domain and base path currently open in the management
page: `https://host[/base]/mcp`. Use **Generate / Reset Token** to create a
bearer token. The raw token is shown only once in the reset response, together
with copyable Codex CLI, Claude Code CLI, and generic JSON snippets. Resetting
it immediately invalidates the prior token; AList stores only its SHA-256 hash.

Expose the endpoint only through HTTPS. Clients send `Authorization: Bearer <token>`.

Use `docs_query` first for daily work: it returns `path`, `section_id`, `snippet`, and `revision` for direct use with `docs_edit`. Explicit `all` requires every searchable term; omitting the mode tries `all` and then reports any fallback to `any`. Use `any` for broad recall, `exact` for a literal content phrase, and `path` for a literal relative document path. `smart` remains a compatibility alias for `any`. `include_context` defaults to false to avoid repeating result snippets; enable it only for clients that need a concatenated text context. Search results are revalidated against document storage before being returned, so deleted or superseded index entries are never exposed. Use `docs_read` only for more detail: `section_id` reads the matching section, `outline=true` lists headings, and `offset`/`limit` pages a document. A read without those options returns a 4096-byte UTF-8-safe first page and `next_cursor` when truncated; pass it as `cursor` to continue (`next_offset` remains available for compatibility). `docs_list` pagination cursors are the last returned relative path. Use `docs_edit(kind=create)` to create a new document without a revision. Every other edit kind (`update`, `replace`, `append`, `insert_after`, `section_update`, `patch`, `delete`, or `move`) requires the revision returned by `docs_query` or `docs_read`. A successful `docs_edit(kind=move)` returns the destination document's content SHA-256 in `revision`, unchanged by the move and usable as the next `expected_revision`. `docs_history(include_content=true)` returns each listed historical snapshot. Every path is relative to `docs_root`; only UTF-8 `.md` files are accepted. Invalid parameters include their allowed values in the error response.

The content index is distinct from AList's filename index. Disabling MCP leaves
all documents and their AList storage untouched.

Editing behavior:

- History snapshots are stored under the full mounted document path to isolate document roots. Legacy rows containing only relative paths remain in the database but are not returned: their original root cannot be determined safely. A snapshot must be saved successfully before an existing document is replaced, deleted, or rewritten for encoding normalization.
- Encoding normalization rejects a UTF-8 result larger than `max_read_bytes` before modifying storage. Increase the limit to read and normalize such documents.
- Local uploads stage content beside the destination and rename it into place only after copying succeeds; cancellation or a stream error preserves the original file.
- An edit that reaches storage but fails to update an index returns its committed `revision` and an `index_error` warning. Do not retry using the old revision; repair the index through maintenance. Storage failures and revision conflicts still return errors.
- MCP writes use a process-wide cancelable lock across service handles. Updates, deletes,
  moves, encoding writebacks and rebuild read/index publication are serialized; revisions are checked while
  holding the lock. Lock waits and query validation reads honor request cancellation. This does not coordinate external writers or other processes.
- Hot reloads share the active index writer for the same directory until the last service handle closes, so saving settings or resetting the token does not wait on the old writer's file lock.
- Moves support renaming within the same directory. Before moving, the service rejects an occupied destination or an occupied intermediate name used by a cross-directory move followed by rename. These storage preflight checks are not an atomic transaction with external writers.
- Insertion-only patches require a numbered unified-diff hunk with an old-line count of zero, for example `@@ -0,0 +1 @@` followed by `+new first line`. The new-line position and count must match the insertion; ambiguous bare `@@` additions are rejected instead of silently succeeding. Hunks with existing text must match complete lines exactly once; numbered hunk line counts are validated.
- Patch file headers are ignored only before the first hunk; `---` and `+++` lines inside a hunk remain document edits. Section edits preserve surrounding whitespace using source byte offsets, including paragraphs split into multiple chunks.
- Markdown chunking treats headings inside backtick or tilde fences as code content. Closing fences must use the same marker and at least the opening length. Deploy this parser change and let the normal startup rebuild complete to refresh existing indexed headings and section metadata.

Search behavior:

- `all`, `any`, and `exact` search document titles, aliases, tags, section headings and body text, including ancestor headings. Existing stored headings are queryable without rebuilding the index. Explicit `match_mode=all` requires each whitespace-separated term to match as a phrase in one searchable field of the same section; different terms may match different fields. `exact` requires the phrase within one field and does not join heading and body text. Chinese phrases such as `启动检查` must appear consecutively in the original content (punctuation and whitespace cannot join separated characters); English stopwords are ignored consistently with the index analyzer. It never silently falls back to `any`.
- Omitting `match_mode` tries `all`, then falls back to `any` when no current document matches, reporting partial matching in `recommended_next`.
- `path_prefix` filters the full relative path, including hyphens and Chinese directory names. The index writer selects the `doc` mapping so `path` is indexed as a keyword rather than split into words. Existing indexes are repaired by the normal document rebuild after startup, including paginated cleanup of all legacy chunks with exact stored-path verification; wait for rebuild completion before checking scoped results.
- Snippets show context near a matching query term. Empty-result guidance avoids recommending the current mode or removing an absent path filter.
- Document reads return `next_cursor` when truncated. Pass it as `cursor` with the same path to continue; `offset`/`limit` remain compatible, and offsets inside UTF-8 characters round back to the character start. Editing the document invalidates its old cursors.

Knowledge navigation (no vectors):

- Optional YAML frontmatter accepts `id`, `title`, `aliases: [name, other name]`, and `tags: [tag]`. Both LF and CRLF line endings are supported without rewriting source bytes. Only a valid opening/closing `---` block is metadata; malformed metadata remains ordinary text. Title falls back to the first indexed heading, then the filename. Frontmatter is excluded from body chunks while source byte offsets stay relative to the original document. Even empty or title-only documents receive an index record.
- Bleve weights title/alias/heading/tag matches above body matches. Existing `all`, `exact`, and `path` contracts remain strict; `matched_fields` identifies fields containing the literal full query, and `match_type` distinguishes strict from partial matching. Default fallback remains enabled only when strict matching finds no current document.
- CommonMark links build outgoing links and backlinks using the Goldmark syntax tree, including inline/reference links, nested labels, escaped punctuation, entities and link titles. Relative paths, root-relative paths, URL escapes and fragments are handled; external URLs, images, fragment-only links, code, raw HTML blocks, HTML comments and paths outside the document root are ignored. Inline comments and HTML blocks follow Markdown block boundaries: text on a block comment's closing line remains part of that HTML block. Parsing never renders HTML or executes document content.
- `docs_context(path, section_id?, depth?, budget_chars?)` reads a seed document/section and follows explicit links and backlinks. `path` also accepts a unique declared `id` (without slashes), including IDs ending in `.md`; an existing path takes priority and an absent path falls back to ID lookup. Read errors other than not-found are preserved. Duplicate live IDs fail explicitly. IDs are preserved when the unchanged document moves; links themselves remain explicit paths and are not automatically rewritten.
- Depth defaults to 1 and is limited to 1–3; content plus inter-section separators uses the configured `context_budget_chars` budget (initially 8000, range 1–16000). Candidate reads are capped at 20 documents including unavailable targets; cycles are deduplicated. Each returned section includes path, revision, section ID and source offsets; truncated section content keeps the original section offsets. `relations` reports missing/unreadable targets as `exists=false`, and `truncated` reports budget/candidate limits. Context decodes document encodings in memory without rewriting storage; backlinks and ID lookups revalidate revisions.
- Deployment uses the existing asynchronous startup rebuild to populate new dynamic fields for old documents. No metadata, aliases, tags or business relationships are invented or written into old documents. Existing startup encoding normalization behavior remains unchanged. Existing maintenance status reports rebuild progress/failures; no extra database or model service is required.
