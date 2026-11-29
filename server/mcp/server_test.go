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

	_ "github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/docs"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMCPRejectsMissingBearerToken(t *testing.T) {
	sum := sha256.Sum256([]byte("secret"))
	h := auth(conf.MCPConfig{TokenHash: hex.EncodeToString(sum[:])}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestRuntimeCloseStopsMaintenance(t *testing.T) {
	stop := make(chan struct{})
	state := runtimeState{maintenanceStop: stop}
	state.close()
	select {
	case <-stop:
	default:
		t.Fatal("maintenance loop was not stopped")
	}
}

func TestStatusReturnsActiveDocumentStatus(t *testing.T) {
	previous := active.Swap(&runtimeState{svc: &docs.Service{}})
	t.Cleanup(func() { active.Store(previous) })
	_, ok := Status()
	if !ok {
		t.Fatal("expected active MCP status")
	}
}

func TestEditMoveReturnsRevisionUsableForNextEdit(t *testing.T) {
	ctx := context.Background()
	previousConfig := conf.Conf
	conf.Conf = conf.DefaultConfig()
	t.Cleanup(func() { conf.Conf = previousConfig })
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	t.Cleanup(db.Close)
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "alist"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(root, "mocker"), 0o755))
	const content = "# 移动测试\n\n内容保持不变。\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "alist", "source.md"), []byte(content), 0o644))
	mount := "/docs-" + t.Name()
	_, err = op.CreateStorage(ctx, model.Storage{MountPath: mount, Driver: "Local", Addition: `{"root_folder_path":"` + root + `"}`})
	require.NoError(t, err)
	sum := sha256.Sum256([]byte("test-token"))
	state, err := newRuntime(conf.MCPConfig{DocsRoot: mount, TokenHash: hex.EncodeToString(sum[:]), IndexDir: filepath.Join(t.TempDir(), "index"), MaxReadBytes: 4096, MaxWriteBytes: 4096, HistoryLimit: 2})
	require.NoError(t, err)
	t.Cleanup(state.close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer test-token")
		state.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client := protocol.NewClient(&protocol.Implementation{Name: "move-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &protocol.StreamableClientTransport{Endpoint: server.URL}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		result, err := session.CallTool(ctx, &protocol.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		require.False(t, result.IsError, "%+v", result.Content)
		encoded, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		var output map[string]any
		require.NoError(t, json.Unmarshal(encoded, &output))
		return output
	}
	before := call("docs_read", map[string]any{"path": "alist/source.md"})
	moved := call("docs_edit", map[string]any{"kind": "move", "path": "alist/source.md", "to": "mocker/renamed.md", "expected_revision": before["revision"]})
	after := call("docs_read", map[string]any{"path": "mocker/renamed.md"})
	want := sha256.Sum256([]byte(content))
	require.Equal(t, hex.EncodeToString(want[:]), moved["revision"])
	require.Equal(t, after["revision"], moved["revision"])
	require.Equal(t, content, after["content"])
	call("docs_edit", map[string]any{"kind": "append", "path": "mocker/renamed.md", "content": "后续编辑。", "expected_revision": moved["revision"]})
	updated := call("docs_read", map[string]any{"path": "mocker/renamed.md"})
	require.Contains(t, updated["content"], "后续编辑。")
	{
		result := call("docs_context", map[string]any{"path": "mocker/renamed.md", "depth": 1, "budget_chars": 100})
		sections, ok := result["sections"].([]any)
		require.True(t, ok)
		require.NotEmpty(t, sections)
		first := sections[0].(map[string]any)
		require.Equal(t, "mocker/renamed.md", first["path"])
		require.Equal(t, updated["revision"], first["revision"])
	}
}
