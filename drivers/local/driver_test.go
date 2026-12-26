package local

import (
	"context"
	"errors"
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
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFailedOverwritePreservesOriginal(t *testing.T) {
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF} {
		t.Run(failure.Error(), func(t *testing.T) {
			dir := t.TempDir()
			destination := filepath.Join(dir, "document.md")
			require.NoError(t, os.WriteFile(destination, []byte("original"), 0o640))
			file := &stream.FileStream{
				Obj:    &model.Object{Name: "document.md", Size: 20},
				Reader: io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(failure)),
			}
			err := (&Local{}).Put(context.Background(), &model.Object{Path: dir, IsFolder: true}, file, func(float64) {})
			require.True(t, errors.Is(err, failure), "%v", err)
			content, err := os.ReadFile(destination)
			require.NoError(t, err)
			require.Equal(t, "original", string(content))
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1, "failed writes must remove temporary files")
		})
	}
}

func TestOverwritePreservesPermissions(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "document.md")
	require.NoError(t, os.WriteFile(destination, []byte("original"), 0o640))
	file := &stream.FileStream{Obj: &model.Object{Name: "document.md", Size: 3}, Reader: strings.NewReader("new")}
	require.NoError(t, (&Local{}).Put(context.Background(), &model.Object{Path: dir, IsFolder: true}, file, func(float64) {}))
	content, err := os.ReadFile(destination)
	require.NoError(t, err)
	require.Equal(t, "new", string(content))
	info, err := os.Stat(destination)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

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
