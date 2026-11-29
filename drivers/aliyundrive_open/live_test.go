package aliyundrive_open

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Opt in only: use a private directory containing credentials.json from the official
// authorization flow. No credentials or account file names are emitted in test logs.
func TestLiveOfficialApplication(t *testing.T) {
	folder := os.Getenv("ALIST_ALI_LIVE_DIR")
	if folder == "" {
		t.Skip("set ALIST_ALI_LIVE_DIR to run against an explicitly authorized account")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	credentials := filepath.Join(folder, "credentials.json")
	data, err := os.ReadFile(credentials)
	if err != nil {
		t.Fatal("read private credentials failed")
	}
	var grant struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int64  `json:"expires_in"`
	}
	if json.Unmarshal(data, &grant) != nil || grant.Refresh == "" {
		t.Fatal("invalid private credentials")
	}
	info, err := os.Stat(credentials)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Addition{RootID: driver.RootID{RootFolderID: "root"}, RefreshToken: grant.Refresh, AccessToken: grant.Access, ExpiresAt: info.ModTime().Unix() + grant.Expires, DriveType: "default"}
	conn, err := gorm.Open(sqlite.Open(filepath.Join(folder, "live.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal("open private database failed")
	}
	conf.Conf = conf.DefaultConfig()
	db.Init(conn)
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	_ = os.Chmod(filepath.Join(folder, "live.db"), 0600)
	var storage model.Storage
	if conn.Where("mount_path = ?", "/aliyun-live-verification").First(&storage).Error != nil {
		raw, _ := json.Marshal(cfg)
		storage = model.Storage{MountPath: "/aliyun-live-verification", Driver: "AliyunDriveOpen", Addition: string(raw)}
		if err = db.CreateStorage(&storage); err != nil {
			t.Fatal("save private storage failed")
		}
	}
	d := &AliyunDriveOpen{Storage: storage}
	if json.Unmarshal([]byte(storage.Addition), d.GetAddition()) != nil {
		t.Fatal("decode saved config failed")
	}
	if err = d.Init(ctx); err != nil {
		t.Fatal("initialize:", err)
	}
	defer d.Drop(context.Background())
	root, err := d.GetRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := d.List(ctx, root, model.ListArgs{})
	if err != nil {
		t.Fatal("list root:", err)
	}
	t.Logf("initialized real account; root listing succeeded (%d objects; names suppressed)", len(objects))
	name := fmt.Sprintf("alist-integration-test-%d", time.Now().UnixNano())
	var tree model.Obj
	find := func(parent model.Obj, name string) (model.Obj, error) {
		for attempt := 0; attempt < 4; attempt++ {
			items, e := d.List(ctx, parent, model.ListArgs{})
			if e != nil {
				return nil, e
			}
			for _, item := range items {
				if item.GetName() == name {
					return item, nil
				}
			}
			if e = wait(ctx, 500*time.Millisecond); e != nil {
				return nil, e
			}
		}
		return nil, fmt.Errorf("test object not visible after bounded retries")
	}
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		if tree == nil {
			items, e := d.List(cleanupCtx, root, model.ListArgs{})
			if e != nil {
				t.Error("cannot verify test directory cleanup:", e)
				return
			}
			for _, item := range items {
				if item.GetName() == name {
					tree = item
					break
				}
			}
		}
		if tree == nil {
			return
		}
		if e := d.Remove(cleanupCtx, tree); e != nil {
			t.Error("test directory cleanup:", e)
			return
		}
		items, e := d.List(cleanupCtx, root, model.ListArgs{})
		if e != nil {
			t.Error("cleanup verification:", e)
			return
		}
		for _, item := range items {
			if item.GetID() == tree.GetID() {
				t.Error("test directory still visible after trash")
				return
			}
		}
		t.Log("test directory moved to recycle bin; absence verified")
	}()
	if err = d.MakeDir(ctx, root, name); err != nil {
		t.Fatal("create test directory:", err)
	}
	tree, err = find(root, name)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the generated directory identity privately so interrupted runs can be cleaned.
	journal, _ := json.Marshal(map[string]string{"directory_name": name, "directory_id": tree.GetID()})
	if err = os.WriteFile(filepath.Join(folder, "test-directory.json"), journal, 0600); err != nil {
		t.Fatal("write private cleanup journal failed")
	}
	if err = d.MakeDir(ctx, tree, "destination"); err != nil {
		t.Fatal("create destination:", err)
	}
	destination, err := find(tree, "destination")
	if err != nil {
		t.Fatal(err)
	}
	var uploaded model.Obj
	var payload []byte
	for _, test := range []struct {
		name string
		size int
	}{{"empty.bin", 0}, {"中文-small.bin", 3073}, {"multipart.bin", 16*1024*1024 + 17}} {
		t.Run(test.name, func(t *testing.T) {
			content := bytes.Repeat([]byte("v"), test.size)
			source := &stream.FileStream{Ctx: ctx, Obj: &model.Object{Name: test.name, Size: int64(len(content))}, Reader: bytes.NewReader(content)}
			obj, e := d.Put(ctx, tree, source, nil)
			if e != nil {
				t.Fatal("upload:", e)
			}
			if obj.GetSize() != int64(len(content)) {
				t.Fatal("wrong uploaded size")
			}
			listed, e := find(tree, test.name)
			if e != nil || listed.GetID() != obj.GetID() {
				t.Fatal("uploaded file not listed")
			}
			if test.name == "multipart.bin" {
				uploaded = obj
				payload = content
			}
			link, e := d.Link(ctx, obj, model.LinkArgs{})
			if e != nil {
				t.Fatal("get download URL:", e)
			}
			downloadStart := time.Now()
			remote, e := stream.NewSeekableStream(stream.FileStream{Ctx: ctx, Obj: obj}, link)
			if e != nil {
				t.Fatal("create remote download stream:", e)
			}
			defer remote.Close()
			destination := t.TempDir()
			localDriver := &local.Local{}
			if e = localDriver.Put(ctx, &model.Object{Path: destination, IsFolder: true}, remote, func(float64) {}); e != nil {
				t.Fatal("copy remote to Local:", e)
			}
			got, e := os.ReadFile(filepath.Join(destination, obj.GetName()))
			if e != nil || sha256.Sum256(got) != sha256.Sum256(content) {
				t.Fatal("local download SHA-256 mismatch")
			}

			t.Logf("uploaded/listed/downloaded %d bytes; SHA-256 matches; download elapsed=%s", len(content), time.Since(downloadStart).Round(time.Millisecond))
		})
	}
	if uploaded == nil {
		t.Fatal("multipart upload unavailable for mutation tests")
	}
	t.Run("rename-move-copy-trash", func(t *testing.T) {
		if err = d.Rename(ctx, uploaded, "renamed.bin"); err != nil {
			t.Fatal("rename:", err)
		}
		renamed, e := find(tree, "renamed.bin")
		if e != nil {
			t.Fatal(e)
		}
		if err = d.Move(ctx, renamed, destination); err != nil {
			t.Fatal("move:", err)
		}
		moved, e := find(destination, "renamed.bin")
		if e != nil {
			t.Fatal(e)
		}
		if err = d.Copy(ctx, moved, tree); err != nil {
			t.Fatal("copy:", err)
		}
		copied, e := find(tree, "renamed.bin")
		if e != nil {
			t.Fatal(e)
		}
		if copied.GetID() == moved.GetID() || copied.GetSize() != int64(len(payload)) {
			t.Fatal("copy identity/size mismatch")
		}
		if err = d.Remove(ctx, copied); err != nil {
			t.Fatal("trash:", err)
		}
		items, e := d.List(ctx, tree, model.ListArgs{})
		if e != nil {
			t.Fatal(e)
		}
		for _, item := range items {
			if item.GetID() == copied.GetID() {
				t.Fatal("trashed copy still listed")
			}
		}
		t.Log("rename, same-drive move, copy and trash verified")
	})
	t.Run("token-rotation-is-durable", func(t *testing.T) {
		c, e := d.client()
		if e != nil {
			t.Fatal(e)
		}
		c.mu.Lock()
		before := c.cfg.RefreshToken
		c.cfg.ExpiresAt = 0
		c.mu.Unlock()
		if _, e = c.token(ctx, ""); e != nil {
			t.Fatal("official hosted rotation:", e)
		}
		saved, e := db.GetStorageById(storage.ID)
		if e != nil {
			t.Fatal("read private saved grant failed")
		}
		var after Addition
		if json.Unmarshal([]byte(saved.Addition), &after) != nil || after.RefreshToken == "" || after.RefreshToken == before || after.AccessToken == "" || after.ExpiresAt <= time.Now().Unix() {
			t.Fatal("rotated grant was not durably saved")
		}
		t.Log("official hosted service rotated grant; persisted before subsequent use")
	})
	t.Run("restart-reuses-persisted-grant", func(t *testing.T) {
		saved, e := db.GetStorageById(storage.ID)
		if e != nil {
			t.Fatal("read persisted storage failed")
		}
		if e = d.Drop(ctx); e != nil {
			t.Fatal(e)
		}
		d.SetStorage(*saved)
		if e = json.Unmarshal([]byte(saved.Addition), d.GetAddition()); e != nil {
			t.Fatal("decode saved storage failed")
		}
		if e = d.Init(ctx); e != nil {
			t.Fatal("reinitialize:", e)
		}
		if _, e = d.List(ctx, tree, model.ListArgs{}); e != nil {
			t.Fatal("read after reinitialize:", e)
		}
	})
}
