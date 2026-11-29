package local

import (
	"context"
	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBackendPathResolvesToRootPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "storage-root")
	d := &Local{}
	d.Addition.RootFolderPath = root

	require.Equal(t, root, d.BackendPath("/"))
	require.Equal(t, filepath.Join(root, "folder", "file.txt"), d.BackendPath("/folder/file.txt"))
	require.Equal(t, filepath.Join(root, "folder", "nested"), d.BackendPath("folder/nested"))
}

func TestRemoteDownloadFinishesWithoutWaitingForServerEOF(t *testing.T) {
	conf.Conf = conf.DefaultConfig()
	payload := strings.Repeat("a", 4096)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, payload)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	source, err := stream.NewSeekableStream(stream.FileStream{Ctx: ctx, Obj: &model.Object{Name: "download.bin", Size: int64(len(payload)), Modified: time.Now()}}, &model.Link{URL: server.URL})
	require.NoError(t, err)
	defer source.Close()
	dir := t.TempDir()
	d := &Local{}
	err = d.Put(ctx, &model.Object{Path: dir, IsFolder: true}, source, func(float64) {})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "download.bin"))
	require.NoError(t, err)
	require.Equal(t, payload, string(data))
}
