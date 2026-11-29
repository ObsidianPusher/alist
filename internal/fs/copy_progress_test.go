package fs

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
)

func TestCopyProgressKeepsSubOnePercentValues(t *testing.T) {
	task := &CopyTask{}
	task.initProgress(400_000_000)
	task.beginFileProgress(400_000_000)
	for _, percent := range []float64{0.1, 0.5, 0.9, 1, 2, 25, 50, 99, 100} {
		task.updateFileProgress(percent)
		// Before completion, progress may lag by the 1% persistence step,
		// but must never jump ahead of the bytes actually copied.
		if got := task.GetProgress(); got > percent || math.Abs(got-percent) >= 1 {
			t.Fatalf("after copying %g%%, task progress = %g%%", percent, got)
		}
	}
	task.completeFileProgress()
	if task.DoneBytes != 400_000_000 || task.GetProgress() != 100 {
		t.Fatalf("completion: done=%d progress=%g", task.DoneBytes, task.GetProgress())
	}
}

func TestHTTPToLocalCopyProgressTracksTransferredBytes(t *testing.T) {
	const size = 32 << 20
	payload := make([]byte, size)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, bytes.NewReader(payload))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	source, err := stream.NewSeekableStream(stream.FileStream{
		Ctx: ctx, Obj: &model.Object{Name: "large.bin", Size: size, Modified: time.Now()},
	}, &model.Link{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	task := &CopyTask{}
	task.initProgress(size)
	task.beginFileProgress(size)
	dir := t.TempDir()
	destination := &local.Local{}
	sawSubOnePercent := false
	err = destination.Put(ctx, &model.Object{Path: dir, IsFolder: true}, source, func(percent float64) {
		if percent > 0 && percent < 1 {
			sawSubOnePercent = true
		}
		task.updateFileProgress(percent)
		if got := task.GetProgress(); got > percent+0.001 || percent-got > 1.001 {
			t.Fatalf("HTTP to Local: copied %g%%, task reports %g%%", percent, got)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sawSubOnePercent {
		t.Fatal("transfer did not exercise progress below 1%")
	}
	task.completeFileProgress()
	info, err := os.Stat(filepath.Join(dir, "large.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != size || task.DoneBytes != size || task.GetProgress() != 100 {
		t.Fatalf("completed: disk=%d done=%d progress=%g", info.Size(), task.DoneBytes, task.GetProgress())
	}
}
