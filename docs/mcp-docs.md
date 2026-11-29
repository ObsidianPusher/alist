# Embedded document MCP

Use **Management → Settings → MCP Documents** to configure the embedded MCP
service. Configuration is stored in AList's database, never in the application
configuration file. Choose a mounted folder as the document root, set limits
and history count, then save; the running MCP handler reloads immediately.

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

- Moves support renaming within the same directory. Before moving, the service rejects an occupied destination or an occupied intermediate name used by a cross-directory move followed by rename. These storage preflight checks are not an atomic transaction with external writers.
- Insertion-only patches require a numbered unified-diff hunk with an old-line count of zero, for example `@@ -0,0 +1 @@` followed by `+new first line`. The new-line position and count must match the insertion; ambiguous bare `@@` additions are rejected instead of silently succeeding. Hunks with existing text retain unique exact-text matching.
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
- Depth defaults to 1 and is limited to 1–3; content plus inter-section separators defaults to an 8000-character budget (1–16000). Candidate reads are capped at 20 documents including unavailable targets; cycles are deduplicated. Each returned section includes path, revision, section ID and source offsets; truncated section content keeps the original section offsets. `relations` reports missing/unreadable targets as `exists=false`, and `truncated` reports budget/candidate limits. Context decodes document encodings in memory without rewriting storage; backlinks and ID lookups revalidate revisions.
- Deployment uses the existing asynchronous startup rebuild to populate new dynamic fields for old documents. No metadata, aliases, tags or business relationships are invented or written into old documents. Existing startup encoding normalization behavior remains unchanged. Existing maintenance status reports rebuild progress/failures; no extra database or model service is required.
