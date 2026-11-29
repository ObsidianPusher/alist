package stream

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/pkg/http_range"
)

func TestSeekableStreamReadReturnsRemoteOpenError(t *testing.T) {
	want := errors.New("remote request failed")
	source := &model.RangeReadCloser{RangeReader: func(context.Context, http_range.Range) (io.ReadCloser, error) { return nil, want }}
	ss, err := NewSeekableStream(FileStream{Ctx: context.Background(), Obj: &model.Object{Name: "file", Size: 3}}, &model.Link{RangeReadCloser: source})
	if err != nil {
		t.Fatal(err)
	}
	n, err := ss.Read(make([]byte, 3))
	if n != 0 || !errors.Is(err, want) {
		t.Fatalf("remote failure swallowed: n=%d err=%v", n, err)
	}
}
