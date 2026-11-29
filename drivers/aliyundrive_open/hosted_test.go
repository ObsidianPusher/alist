package aliyundrive_open

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/alist-org/alist/v3/internal/model"
)

func TestOfficialApplicationRefreshUsesHostedService(t *testing.T) {
	calls := 0
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/alist/ali_open/token" {
			calls++
			if r.Method != "POST" || r.Header.Get("Authorization") != "" {
				t.Error("invalid hosted request headers/method")
			}
			var b map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["refresh_token"] != "refresh-old" || b["grant_type"] != "refresh_token" || b["client_secret"] != nil || b["client_id"] != nil {
				t.Error("wrong hosted grant payload")
			}
			fmt.Fprint(w, `{"access_token":"access-new","refresh_token":"refresh-new","expires_in":7200}`)
			return
		}
		if r.URL.Path != "/adrive/v1.0/openFile/list" {
			t.Error("incorrect endpoint")
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Authorization") != "Bearer access-new" {
			t.Error("stale access token")
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	c.http.Transport = rewriteAPITransport{base: c.base, delegate: c.http.Transport}
	c.cfg.ClientID = ""
	c.cfg.ClientSecret = ""
	c.cfg.ExpiresAt = 0
	saved := false
	c.persist = func(a Addition) error { saved = a.RefreshToken == "refresh-new"; return nil }
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !saved {
		t.Fatal("official grant not rotated and persisted")
	}
}

func TestInitRejectsPartialOwnApplicationCredentials(t *testing.T) {
	for _, cfg := range []Addition{{ClientID: "app", RefreshToken: "grant"}, {ClientSecret: "secret", RefreshToken: "grant"}} {
		d := &AliyunDriveOpen{Addition: cfg}
		if err := d.Init(context.Background()); err == nil {
			t.Fatal("partial application credentials accepted")
		}
	}
}
