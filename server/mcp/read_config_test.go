package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestReadUsesConfiguredDefaultAndExplicitLimit(t *testing.T) {
	ctx := context.Background()
	previous := conf.Conf
	conf.Conf = conf.DefaultConfig()
	t.Cleanup(func() { conf.Conf = previous })
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	t.Cleanup(db.Close)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "read.md"), []byte("abcdefghijklmnop"), 0o644))
	mount := "/docs-" + t.Name()
	_, err = op.CreateStorage(ctx, model.Storage{MountPath: mount, Driver: "Local", Addition: `{"root_folder_path":"` + root + `"}`})
	require.NoError(t, err)
	cfg := conf.DefaultMCPConfig()
	cfg.DocsRoot, cfg.IndexDir = mount, filepath.Join(t.TempDir(), "index")
	sum := sha256.Sum256([]byte("test-token"))
	cfg.TokenHash = hex.EncodeToString(sum[:])
	require.NoError(t, json.Unmarshal([]byte(`{"default_read_bytes":8}`), &cfg))
	state, err := newRuntime(cfg)
	require.NoError(t, err)
	t.Cleanup(state.close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer test-token")
		state.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client := protocol.NewClient(&protocol.Implementation{Name: "read-config-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &protocol.StreamableClientTransport{Endpoint: server.URL}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	read := func(args map[string]any) map[string]any {
		t.Helper()
		args["path"] = "read.md"
		result, err := session.CallTool(ctx, &protocol.CallToolParams{Name: "docs_read", Arguments: args})
		require.NoError(t, err)
		require.False(t, result.IsError, "%+v", result.Content)
		encoded, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		var output map[string]any
		require.NoError(t, json.Unmarshal(encoded, &output))
		return output
	}
	first := read(map[string]any{})
	require.Equal(t, "abcdefgh", first["content"])
	require.Equal(t, "ijklmnop", read(map[string]any{"cursor": first["next_cursor"]})["content"])
	require.Equal(t, "abcd", read(map[string]any{"limit": 4})["content"])
	require.Equal(t, "abcdefghijkl", read(map[string]any{"limit": 12})["content"])
	require.Equal(t, "efghijkl", read(map[string]any{"offset": 4})["content"])
	require.Eventually(t, func() bool { return !state.svc.Status().Running }, 5*time.Second, time.Millisecond)
	generation := state.svc.Status().Generation
	failed, err := session.CallTool(ctx, &protocol.CallToolParams{Name: "docs_edit", Arguments: map[string]any{"kind": "update", "path": "read.md", "content": "updated", "expected_revision": "wrong"}})
	require.NoError(t, err)
	require.True(t, failed.IsError)
	require.Equal(t, generation, state.svc.Status().Generation, "failed edits must not trigger maintenance")
	edited, err := session.CallTool(ctx, &protocol.CallToolParams{Name: "docs_edit", Arguments: map[string]any{"kind": "create", "path": "created.md", "content": "new content"}})
	require.NoError(t, err)
	require.False(t, edited.IsError, "%+v", edited.Content)
	require.Equal(t, generation, state.svc.Status().Generation, "successful edits must not trigger a full scan")
	for _, edit := range []map[string]any{
		{"kind": "update", "content": "needle initial"},
		{"kind": "replace", "old_text": "initial", "new_text": "replaced"},
		{"kind": "append", "content": "appended"},
		{"kind": "insert_after", "anchor": "replaced", "content": " inserted"},
		{"kind": "section_update", "content": "needle section"},
		{"kind": "patch", "patch": "@@ -1 +1 @@\n-needle section\n+needle patched"},
		{"kind": "move", "to": "moved.md"},
		{"kind": "delete"},
	} {
		p := "created.md"
		if edit["kind"] == "delete" {
			p = "moved.md"
		}
		current, err := state.svc.Read(ctx, p, 0, 0)
		require.NoError(t, err)
		edit["path"], edit["expected_revision"] = p, current.Revision
		if edit["kind"] == "section_update" {
			outline, err := state.svc.Outline(ctx, p)
			require.NoError(t, err)
			edit["section_id"] = outline.Sections[0].ID
		}
		result, err := session.CallTool(ctx, &protocol.CallToolParams{Name: "docs_edit", Arguments: edit})
		require.NoError(t, err)
		require.False(t, result.IsError, "%s: %+v", edit["kind"], result.Content)
		query, err := state.svc.Query("needle", "", "all", 5, 100)
		require.NoError(t, err)
		if edit["kind"] == "delete" {
			require.Empty(t, query.Results)
		} else {
			require.Len(t, query.Results, 1)
			if edit["kind"] == "move" {
				require.Equal(t, "moved.md", query.Results[0].Path)
			} else {
				require.Equal(t, "created.md", query.Results[0].Path)
			}
		}
		require.Equal(t, generation, state.svc.Status().Generation, "%s must update only affected documents", edit["kind"])
	}
	require.Never(t, func() bool { return state.svc.Status().Generation != generation }, 50*time.Millisecond, time.Millisecond)
	generation = state.svc.Status().Generation
	// Exercise the real timer with a short duration; configuration parsing is
	// covered separately without waiting minutes in a unit test.
	timer := &runtimeState{svc: state.svc, maintenanceStop: make(chan struct{}), maintenanceInterval: 20 * time.Millisecond}
	defer close(timer.maintenanceStop)
	timer.startMaintenance()
	require.Eventually(t, func() bool { return state.svc.Status().Generation != generation }, time.Second, time.Millisecond, "the automatic maintenance timer must trigger a scan")
}

func TestChunkReloadReindexesEditsFromOldRuntime(t *testing.T) {
	ctx := context.Background()
	previous := conf.Conf
	conf.Conf = conf.DefaultConfig()
	t.Cleanup(func() { conf.Conf = previous })
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	t.Cleanup(db.Close)
	root := t.TempDir()
	mount := "/docs-" + t.Name()
	_, err = op.CreateStorage(ctx, model.Storage{MountPath: mount, Driver: "Local", Addition: `{"root_folder_path":"` + root + `"}`})
	require.NoError(t, err)
	for _, editBeforeSwap := range []bool{false, true} {
		t.Run(map[bool]string{false: "edit_after_swap", true: "edit_before_swap"}[editBeforeSwap], func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(root, "reload.md"), []byte("oldneedle"), 0o644))
			cfg := conf.DefaultMCPConfig()
			cfg.DocsRoot, cfg.IndexDir = mount, filepath.Join(t.TempDir(), "old-index")
			sum := sha256.Sum256([]byte("test-token"))
			cfg.TokenHash = hex.EncodeToString(sum[:])
			old, err := newRuntime(cfg)
			require.NoError(t, err)
			t.Cleanup(old.close)
			require.True(t, old.acquire())
			released := false
			defer func() {
				if !released {
					old.release()
				}
			}()
			cfg.ChunkChars, cfg.IndexDir = 600, filepath.Join(t.TempDir(), "new-index")
			fresh, err := newRuntime(cfg)
			require.NoError(t, err)
			t.Cleanup(fresh.close)
			require.Eventually(t, func() bool { return !fresh.svc.Status().Running }, 5*time.Second, time.Millisecond)
			require.Eventually(t, func() bool { return !old.svc.Status().Running }, 5*time.Second, time.Millisecond)
			freshGeneration, oldGeneration := fresh.svc.Status().Generation, old.svc.Status().Generation
			previousActive := active.Swap(old)
			t.Cleanup(func() { active.Store(previousActive) })
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("Authorization", "Bearer test-token")
				old.handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			client := protocol.NewClient(&protocol.Implementation{Name: "reload-test", Version: "1"}, nil)
			session, err := client.Connect(ctx, &protocol.StreamableClientTransport{Endpoint: server.URL}, nil)
			require.NoError(t, err)
			defer session.Close()
			if !editBeforeSwap {
				active.Store(fresh)
				old.retire()
			}
			read, err := old.svc.Read(ctx, "reload.md", 0, 0)
			require.NoError(t, err)
			result, err := session.CallTool(ctx, &protocol.CallToolParams{Name: "docs_edit", Arguments: map[string]any{"kind": "update", "path": "reload.md", "content": "newneedle", "expected_revision": read.Revision}})
			require.NoError(t, err)
			require.False(t, result.IsError, "%+v", result.Content)
			if !editBeforeSwap {
				require.Eventually(t, func() bool {
					query, err := fresh.svc.Query("newneedle", "", "all", 5, 100)
					return err == nil && len(query.Results) == 1
				}, 5*time.Second, time.Millisecond, "edits must refresh the active index without waiting for old requests to drain")
			}
			if editBeforeSwap {
				active.Store(fresh)
				old.retire()
			}
			// Closing the old request must also cover edits completed before the swap.
			old.release()
			released = true
			require.Eventually(t, func() bool {
				query, err := fresh.svc.Query("newneedle", "", "all", 5, 100)
				return err == nil && len(query.Results) == 1
			}, 5*time.Second, time.Millisecond, "the active index must include the successful old-runtime edit")
			require.Eventually(t, func() bool { return !fresh.svc.Status().Running }, 5*time.Second, time.Millisecond)
			generation := fresh.svc.Status().Generation
			require.Equal(t, freshGeneration, generation, "old-runtime edits and retirement must not trigger full scans")
			require.Equal(t, oldGeneration, old.svc.Status().Generation, "old-runtime edits must not trigger full scans")
			require.NoError(t, refreshActive(ctx, mount+"/another-root", old.svc, "reload.md"))
			require.Equal(t, generation, fresh.svc.Status().Generation, "an edit to a different root must not refresh the active index")
		})
	}
}
