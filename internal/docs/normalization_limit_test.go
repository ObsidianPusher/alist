package docs

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alist-org/alist/v3/internal/fs"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestNormalizationRejectsExpansionBeyondReadLimit(t *testing.T) {
	s := setupListService(t)
	ctx := context.Background()
	raw, e := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(strings.Repeat("钢渣", 200)))
	require.NoError(t, e)
	require.Len(t, raw, 800)
	require.NoError(t, fs.PutDirectly(ctx, s.config.DocsRoot, &stream.FileStream{Obj: &model.Object{Name: "legacy.md", Size: int64(len(raw))}, Reader: bytes.NewReader(raw), Mimetype: "text/markdown"}))
	_, e = s.ReadWithCursor(ctx, "legacy.md", "", 100)
	require.Error(t, e)
	full, e := s.fullPath("legacy.md")
	require.NoError(t, e)
	kept, _, _, e := s.readBytes(ctx, full, 0, 0)
	require.NoError(t, e)
	require.Equal(t, raw, kept)
}
