package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/alist-org/alist/v3/internal/db"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDeletePreservesDocumentWhenHistoryFails(t *testing.T) {
	s := setupListService(t)
	ctx := context.Background()
	old, e := s.Read(ctx, "README.md", 0, 0)
	require.NoError(t, e)
	database := db.GetDb()
	require.NoError(t, database.Callback().Create().Before("gorm:create").Register("audit_fail_history", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "DocsHistory" {
			tx.AddError(errors.New("injected history failure"))
		}
	}))
	require.ErrorContains(t, s.Delete(ctx, "README.md", old.Revision), "injected history failure")
	history, e := s.History("README.md", "", true)
	require.NoError(t, e)
	require.Empty(t, history)
	kept, e := s.Read(ctx, "README.md", 0, 0)
	require.NoError(t, e)
	require.Equal(t, "root", kept.Content)
}

func TestHistoryIsScopedToDocumentRoot(t *testing.T) {
	s := setupListService(t)
	ctx := context.Background()
	old, e := s.Read(ctx, "README.md", 0, 0)
	require.NoError(t, e)
	_, e = s.Update(ctx, "README.md", "new", &old.Revision)
	require.NoError(t, e)
	other := &Service{config: s.config, index: s.index}
	other.config.DocsRoot += "/guides"
	_, e = other.Read(ctx, "README.md", 0, 0)
	require.Error(t, e)
	history, e := other.History("README.md", "", true)
	require.NoError(t, e)
	require.Empty(t, history)
}

func TestPatchRejectsPartialLineMatch(t *testing.T) {
	_, e := applyUnifiedPatch("prefix onlysuffix\n", "@@ -1 +1 @@\n-only\n+replacement")
	require.Error(t, e)
}

func TestUpdatePreservesDocumentWhenHistoryFails(t *testing.T) {
	s := setupListService(t)
	ctx := context.Background()
	old, err := s.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	database := db.GetDb()
	require.NoError(t, database.Callback().Create().Before("gorm:create").Register("fail_update_history", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "DocsHistory" {
			tx.AddError(errors.New("history unavailable"))
		}
	}))
	_, err = s.Update(ctx, "README.md", "replacement", &old.Revision)
	require.ErrorContains(t, err, "history unavailable")
	kept, err := s.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "root", kept.Content)
}

func TestPatchRejectsMismatchedHunkCounts(t *testing.T) {
	_, err := applyUnifiedPatch("only\n", "@@ -1,2 +1 @@\n-only\n+replacement")
	require.Error(t, err)
}
