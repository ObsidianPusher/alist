package handles

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/xhofe/tache"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestLocalBrowserCompressValidatesPaths(t *testing.T) {
	previousConf, previousDB := conf.Conf, db.GetDb()
	t.Cleanup(func() {
		if previousDB != nil {
			db.Init(previousDB)
		}
		conf.Conf = previousConf
	})
	conf.Conf = conf.DefaultConfig()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "compress.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "input.txt"), []byte("test content"), 0o644))
	mount := "/compress-validation"
	_, err = op.CreateStorage(context.Background(), model.Storage{MountPath: mount, Driver: "Local", Addition: `{"root_folder_path":"` + root + `"}`})
	require.NoError(t, err)
	previousManager := localBrowserCompressTaskManager()
	manager := tache.NewManager[*localBrowserCompressTask](tache.WithRunning(false))
	localBrowserCompressTaskManagerInst = manager
	defer func() { localBrowserCompressTaskManagerInst = previousManager }()
	for _, tc := range []struct {
		name, base, dir, archive string
		code                     int
	}{
		{"parent", "/", mount, "../escaped.zip", 400},
		{"nested", "/", mount, "nested/archive.zip", 400},
		{"backslash", "/", mount, `..\escaped.zip`, 400},
		{"dot", "/", mount, ".", 400},
		{"dotdot", "/", mount, "..", 400},
		{"scoped user", mount, "/", "valid.zip", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"dir": tc.dir, "names": []string{"input.txt"}, "archive_name": tc.archive})
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/fs/local_browser/compress", strings.NewReader(string(payload)))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set("user", &model.User{ID: 42, BasePath: tc.base, Permission: 1 << 3})
			LocalBrowserCompress(c)
			var response struct {
				Code int `json:"code"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
			// Remove queued tasks even when the assertion fails; workers stay paused.
			queued := manager.GetAll()
			defer func() {
				for _, task := range queued {
					manager.Remove(task.GetID())
				}
			}()
			require.Equal(t, tc.code, response.Code, rec.Body.String())
			if tc.code == 200 {
				require.Len(t, queued, 1)
				require.NoError(t, queued[0].Run())
				require.FileExists(t, filepath.Join(root, "valid.zip"))
			} else {
				require.Empty(t, queued)
			}
		})
	}
}
