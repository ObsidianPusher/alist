package aliyundrive_open

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestInitChoosesConfiguredDriveAndPersistsRotation(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprintf("hosted=%v", hosted), func(t *testing.T) {
			_, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth/access_token", "/alist/ali_open/token":
					fmt.Fprint(w, `{"access_token":"access-new","refresh_token":"refresh-new","expires_in":7200}`)
				case "/adrive/v1.0/user/getDriveInfo":
					fmt.Fprint(w, `{"default_drive_id":"default","resource_drive_id":"resource"}`)
				default:
					t.Errorf("unexpected API %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			conn, err := gorm.Open(sqlite.Open("file:aliyun-init?mode=memory&cache=shared"), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			conf.Conf = conf.DefaultConfig()
			db.Init(conn)
			cfg := Addition{ClientID: "app", ClientSecret: "secret", RefreshToken: "refresh-old", DriveType: "resource", RootID: driver.RootID{RootFolderID: "root"}}
			if hosted {
				cfg.ClientID = ""
				cfg.ClientSecret = ""
			}
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			storage := model.Storage{MountPath: "/aliyun-init", Driver: "AliyunDriveOpen", Addition: string(raw), Remark: "preserve"}
			if err = db.CreateStorage(&storage); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.DeleteStorageById(storage.ID) })
			d := &AliyunDriveOpen{Storage: storage, transport: rewriteAPITransport{base: c.base, delegate: c.http.Transport}}
			if err = json.Unmarshal(raw, d.GetAddition()); err != nil {
				t.Fatal(err)
			}
			if err = d.Init(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer d.Drop(context.Background())
			state, err := d.client()
			if err != nil {
				t.Fatal(err)
			}
			if state.driveID != "resource" {
				t.Fatalf("wrong drive: %s", state.driveID)
			}
			got, err := db.GetStorageById(storage.ID)
			if err != nil {
				t.Fatal(err)
			}
			var saved Addition
			if err = json.Unmarshal([]byte(got.Addition), &saved); err != nil {
				t.Fatal(err)
			}
			if saved.RefreshToken != "refresh-new" || saved.AccessToken != "access-new" || saved.ExpiresAt <= time.Now().Unix() || got.Remark != "preserve" {
				t.Fatal("rotation not durably saved")
			}
		})
	}
}

type rewriteAPITransport struct {
	base     string
	delegate http.RoundTripper
}

func (tr rewriteAPITransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	u := *r.URL
	target, _ := http.NewRequest(r.Method, tr.base, nil)
	u.Scheme, u.Host = target.URL.Scheme, target.URL.Host
	req.URL = &u
	req.Host = u.Host
	return tr.delegate.RoundTrip(req)
}

func TestInitRejectsMissingCredentials(t *testing.T) {
	d := &AliyunDriveOpen{}
	if err := d.Init(context.Background()); err == nil {
		t.Fatal("accepted empty credentials")
	}
}
