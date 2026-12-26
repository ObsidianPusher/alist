package handles

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	"github.com/alist-org/alist/v3/internal/setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMCPConfigRejectsInvalidDefaultReadBytes(t *testing.T) {
	for _, value := range []string{"0", "-1", "1.5"} {
		t.Run(value, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"docs_root":"/docs","max_read_bytes":1048576,"max_write_bytes":1048576,"history_limit":50,"default_read_bytes":`+value+`}`))
			c.Request.Header.Set("Content-Type", "application/json")
			SaveMCPConfig(c)
			var response struct {
				Code int `json:"code"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.Equal(t, 400, response.Code)
		})
	}
}

func TestGetMCPConfigReturnsDefaultReadBytes(t *testing.T) {
	previous, previousDB := conf.Conf, db.GetDb()
	conf.Conf = conf.DefaultConfig()
	t.Cleanup(func() {
		if previousDB != nil {
			db.Init(previousDB)
		}
		conf.Conf = previous
	})
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	require.NoError(t, err)
	db.Init(database)
	t.Cleanup(db.Close)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	GetMCPConfig(c)
	var response struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, "4096", response.Data["default_read_bytes"])
	for key, want := range map[string]string{"context_budget_chars": "8000", "query_budget_chars": "1600", "chunk_chars": "1200", "default_search_limit": "5", "maintenance_interval_minutes": "60"} {
		require.Equal(t, want, response.Data[key], key)
	}
	mount := "/mcp-config-test"
	_, err = op.CreateStorage(context.Background(), model.Storage{MountPath: mount, Driver: "Local", Addition: `{"root_folder_path":"` + t.TempDir() + `"}`})
	require.NoError(t, err)
	for i, tc := range []struct{ suffix, want string }{
		{suffix: `,"default_read_bytes":8192`, want: "8192"},
		{want: "4096"}, // Older clients may omit the new field.
		{suffix: `,"context_budget_chars":6000,"query_budget_chars":2000,"chunk_chars":800,"default_search_limit":3,"maintenance_interval_minutes":15`, want: "4096"},
		{want: "4096"}, // An older client must preserve the saved tuning values.
	} {
		w = httptest.NewRecorder()
		c, _ = gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"enabled":false,"docs_root":"`+mount+`","max_read_bytes":1048576,"max_write_bytes":1048576,"history_limit":50`+tc.suffix+`}`))
		c.Request.Header.Set("Content-Type", "application/json")
		SaveMCPConfig(c)
		var saved struct {
			Code int            `json:"code"`
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
		require.Equal(t, 200, saved.Code, w.Body.String())
		require.Equal(t, tc.want, saved.Data["default_read_bytes"])
		require.Equal(t, tc.want, setting.GetStr(conf.MCPDefaultReadBytes))
		if i >= 2 {
			for key, want := range map[string]string{"context_budget_chars": "6000", "query_budget_chars": "2000", "chunk_chars": "800", "default_search_limit": "3", "maintenance_interval_minutes": "15"} {
				require.Equal(t, want, saved.Data[key], key)
				require.Equal(t, want, setting.GetStr("mcp_"+key))
			}
		}
	}
}

func TestMCPConfigRejectsInvalidTuningBeforePersistence(t *testing.T) {
	for _, key := range []string{"context_budget_chars", "query_budget_chars", "chunk_chars", "default_search_limit", "maintenance_interval_minutes"} {
		for _, value := range []string{"0", "-1", "1.5", "9223372036854775808"} {
			t.Run(key+"/"+value, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"docs_root":"/docs","max_read_bytes":1024,"max_write_bytes":1024,"history_limit":5,"`+key+`":`+value+`}`))
				c.Request.Header.Set("Content-Type", "application/json")
				SaveMCPConfig(c)
				var response struct {
					Code int `json:"code"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
				require.Equal(t, 400, response.Code)
			})
		}
	}
}
