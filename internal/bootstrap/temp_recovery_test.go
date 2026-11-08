package bootstrap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestCleanTempDirPreservesPersistedUploads(t *testing.T) {
	previous := conf.Conf
	t.Cleanup(func() { conf.Conf = previous })
	conf.Conf = conf.DefaultConfig()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "recovery.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	conf.Conf.TempDir = t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	for _, key := range []string{"upload", "baidu_upload"} {
		file := writeTempTestFile(t, conf.Conf.TempDir, "file-"+key, old)
		snapshot, err := json.Marshal([]map[string]string{{"temp_file_path": file}})
		require.NoError(t, err)
		require.NoError(t, db.CreateTaskData(&model.TaskItem{Key: key, PersistData: string(snapshot)}))
	}
	orphan := writeTempTestFile(t, conf.Conf.TempDir, "file-orphan", old)
	CleanTempDir()
	for _, key := range []string{"upload", "baidu_upload"} {
		require.FileExists(t, filepath.Join(conf.Conf.TempDir, "file-"+key))
	}
	_, err = os.Stat(orphan)
	require.True(t, os.IsNotExist(err), "unreferenced temp file should be cleaned")
	// The periodic retention pass uses the same protection, including old payloads.
	orphan = writeTempTestFile(t, conf.Conf.TempDir, "file-periodic-orphan", old)
	cleanupTempFilesPreservingUploads(conf.Conf.TempDir, 24*time.Hour, false)
	for _, key := range []string{"upload", "baidu_upload"} {
		require.FileExists(t, filepath.Join(conf.Conf.TempDir, "file-"+key))
	}
	require.NoFileExists(t, orphan)
	// Corrupt snapshots must fail safe instead of discarding recoverable payloads.
	keep := writeTempTestFile(t, conf.Conf.TempDir, "file-unknown", old)
	require.NoError(t, db.UpdateTaskData(&model.TaskItem{Key: "upload", PersistData: "{"}))
	CleanTempDir()
	require.FileExists(t, keep)
	// Database read failure must also leave payloads alone.
	require.NoError(t, db.UpdateTaskData(&model.TaskItem{Key: "upload", PersistData: "[]"}))
	sqlDB, err := database.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	CleanTempDir()
	require.FileExists(t, keep)
}
