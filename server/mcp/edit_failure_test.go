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
	"sync/atomic"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type queryCancellationDriver struct {
	local.Local
	blocking atomic.Bool
	entered  chan struct{}
	stopped  chan struct{}
	resume   chan struct{}
}

func (d *queryCancellationDriver) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if !d.blocking.Load() {
		return d.Local.Link(ctx, file, args)
	}
	close(d.entered)
	select {
	case <-ctx.Done():
	case <-d.resume:
	}
	close(d.stopped)
	return nil, context.Canceled
}

func TestQueryCancellationStopsStorageRead(t *testing.T) {
	cfg, root := failureTestConfig(t)
	d := &queryCancellationDriver{entered: make(chan struct{}), stopped: make(chan struct{}), resume: make(chan struct{})}
	constructor, err := op.GetDriver("Local")
	require.NoError(t, err)
	op.RegisterDriver(func() driver.Driver { return d })
	cfg.DocsRoot += "-cancel"
	_, err = op.CreateStorage(context.Background(), model.Storage{MountPath: cfg.DocsRoot, Driver: "Local", Addition: `{"root_folder_path":"` + root + `"}`})
	op.RegisterDriver(constructor)
	require.NoError(t, err)
	state, err := newRuntime(cfg)
	require.NoError(t, err)
	t.Cleanup(state.close)
	require.Eventually(t, func() bool { return !state.svc.Status().Running }, 5*time.Second, time.Millisecond)
	d.blocking.Store(true)
	callCtx, cancelCall := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = state.svc.QueryContext(callCtx, "original", "", "all", 5, 1000)
	}()
	defer func() { close(d.resume); cancelCall(); <-finished }()
	select {
	case <-d.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("query did not reach storage")
	}
	cancelCall()
	select {
	case <-d.stopped:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("query storage read ignored request cancellation")
	}
}

func failureTestConfig(t *testing.T) (conf.MCPConfig, string) {
	t.Helper()
	previous := conf.Conf
	conf.Conf = conf.DefaultConfig()
	t.Cleanup(func() { conf.Conf = previous })
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	t.Cleanup(db.Close)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "document.md"), []byte("original"), 0o644))
	cfg := conf.DefaultMCPConfig()
	cfg.DocsRoot, cfg.IndexDir = "/docs-"+t.Name(), filepath.Join(t.TempDir(), "index")
	sum := sha256.Sum256([]byte("test-token"))
	cfg.TokenHash = hex.EncodeToString(sum[:])
	_, err = op.CreateStorage(context.Background(), model.Storage{MountPath: cfg.DocsRoot, Driver: "Local", Addition: `{"root_folder_path":"` + root + `"}`})
	require.NoError(t, err)
	return cfg, root
}

func failureTestSession(t *testing.T, handler http.Handler) *protocol.ClientSession {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer test-token")
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client := protocol.NewClient(&protocol.Implementation{Name: "failure-test", Version: "1"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	session, err := client.Connect(ctx, &protocol.StreamableClientTransport{Endpoint: server.URL}, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		cancel()
		server.CloseClientConnections()
		_ = session.Close()
	})
	return session
}

func TestCommittedEditReturnsRevisionWhenIndexFails(t *testing.T) {
	for _, kind := range []string{"update", "delete", "move", "active_refresh"} {
		t.Run(kind, func(t *testing.T) {
			cfg, root := failureTestConfig(t)
			state, err := newRuntime(cfg)
			require.NoError(t, err)
			t.Cleanup(state.close)
			require.Eventually(t, func() bool { return !state.svc.Status().Running }, 5*time.Second, time.Millisecond)
			before, err := state.svc.Read(context.Background(), "document.md", 0, 0)
			require.NoError(t, err)
			editKind := kind
			if kind == "active_refresh" {
				cfg.IndexDir = filepath.Join(t.TempDir(), "active-index")
				fresh, err := newRuntime(cfg)
				require.NoError(t, err)
				t.Cleanup(fresh.close)
				require.NoError(t, fresh.svc.Close())
				previous := active.Swap(fresh)
				t.Cleanup(func() { active.Store(previous) })
				editKind = "update"
			} else {
				// Closing the real Bleve index simulates an unavailable index writer.
				require.NoError(t, state.svc.Close())
			}
			session := failureTestSession(t, state.handler)
			result, err := session.CallTool(context.Background(), &protocol.CallToolParams{Name: "docs_edit", Arguments: map[string]any{
				"kind": editKind, "path": "document.md", "content": "replacement", "to": "renamed.md", "expected_revision": before.Revision,
			}})
			require.NoError(t, err)
			require.False(t, result.IsError, "the storage edit already committed: %+v", result.Content)
			encoded, err := json.Marshal(result.StructuredContent)
			require.NoError(t, err)
			var output map[string]string
			require.NoError(t, json.Unmarshal(encoded, &output))
			require.NotEmpty(t, output["index_error"])
			switch editKind {
			case "delete":
				require.Equal(t, "deleted", output["revision"])
				_, err := os.Stat(filepath.Join(root, "document.md"))
				require.True(t, os.IsNotExist(err))
			case "move":
				require.Equal(t, before.Revision, output["revision"])
				content, err := os.ReadFile(filepath.Join(root, "renamed.md"))
				require.NoError(t, err)
				require.Equal(t, "original", string(content))
			default:
				want := sha256.Sum256([]byte("replacement"))
				require.Equal(t, hex.EncodeToString(want[:]), output["revision"])
				content, err := os.ReadFile(filepath.Join(root, "document.md"))
				require.NoError(t, err)
				require.Equal(t, "replacement", string(content))
			}
		})
	}
}
