package utils

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type failsAfterPayload struct {
	payload   io.Reader
	extraRead bool
}

func (r *failsAfterPayload) Read(p []byte) (int, error) {
	n, err := r.payload.Read(p)
	if err == io.EOF {
		r.extraRead = true
		return 0, errors.New("waiting for an unnecessary remote EOF")
	}
	return n, err
}
func TestCopyWithCtxStopsAtDeclaredSize(t *testing.T) {
	source := &failsAfterPayload{payload: strings.NewReader("abc")}
	var out strings.Builder
	err := CopyWithCtx(context.Background(), &out, source, 3, func(float64) {})
	if err != nil || source.extraRead || out.String() != "abc" {
		t.Fatalf("read beyond declared file: err=%v extra=%v output=%q", err, source.extraRead, out.String())
	}
}
func TestCopyWithCtxRejectsShortSource(t *testing.T) {
	var out strings.Builder
	err := CopyWithCtx(context.Background(), &out, strings.NewReader("ab"), 3, func(float64) {})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short transfer reported success: %v", err)
	}
}
