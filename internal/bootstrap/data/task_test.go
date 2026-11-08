package data

import (
	"path/filepath"
	"testing"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestFreshDatabasePersistsCompressTasks(t *testing.T) {
	previous := conf.Conf
	t.Cleanup(func() { conf.Conf = previous })
	conf.Conf = conf.DefaultConfig()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "tasks.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	initTasks()
	save := db.UpdateTaskDataFunc("local_browser_compress", true)
	require.NoError(t, save([]byte(`[{"id":"queued-compress"}]`)))
	saved, err := db.GetTaskDataByType("local_browser_compress")
	require.NoError(t, err, "compress persistence reports success but no snapshot row exists")
	require.Contains(t, saved.PersistData, "queued-compress")
	initTasks()
	load := db.GetTaskDataFunc("local_browser_compress", true)
	require.NotNil(t, load)
	snapshot, err := load()
	require.NoError(t, err)
	require.JSONEq(t, `[{"id":"queued-compress"}]`, string(snapshot))
}
