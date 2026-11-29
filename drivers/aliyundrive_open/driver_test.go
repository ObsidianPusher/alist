package aliyundrive_open

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
)

func testDriver(t *testing.T, handler http.HandlerFunc) (*AliyunDriveOpen, *apiClient) {
	t.Helper()
	s := httptest.NewTLSServer(handler)
	t.Cleanup(s.Close)
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &apiClient{http: s.Client(), base: s.URL, life: life, cancel: cancel,
		cfg:     Addition{ClientID: "app", ClientSecret: "secret", RefreshToken: "refresh-old", AccessToken: "access-old", ExpiresAt: time.Now().Add(time.Hour).Unix(), DriveType: "default"},
		driveID: "drive", root: &model.Object{ID: "root", Name: "root", IsFolder: true}, persist: func(Addition) error { return nil }}
	return &AliyunDriveOpen{state: c}, c
}

func TestListReadsAllPages(t *testing.T) {
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access-old" {
			t.Error("missing OAuth bearer")
		}
		var b map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["drive_id"] != "drive" || b["parent_file_id"] != "root" {
			t.Errorf("wrong list scope: %v", b)
		}
		if b["marker"] == "next" {
			fmt.Fprint(w, `{"items":[{"file_id":"2","name":"二.txt","type":"file","size":9}],"next_marker":""}`)
		} else {
			fmt.Fprint(w, `{"items":[{"file_id":"1","name":"目录","type":"folder"}],"next_marker":"next"}`)
		}
	})
	got, err := d.List(context.Background(), &model.Object{ID: "root", IsFolder: true}, model.ListArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].GetID() != "1" || !got[0].IsDir() || got[1].GetName() != "二.txt" || got[1].GetSize() != 9 {
		t.Fatalf("incomplete list: %+v", got)
	}
}

func TestListRejectsRepeatedMarker(t *testing.T) {
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"items":[],"next_marker":"same"}`) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := d.List(ctx, &model.Object{ID: "root"}, model.ListArgs{})
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("must detect marker loop, got %v", err)
	}
}

func TestLinkUsesExpiration(t *testing.T) {
	expiry := time.Now().Add(10 * time.Minute).UTC()
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"url":"https://download.example/file","method":"GET","expiration":%q}`, expiry.Format(time.RFC3339))
	})
	got, err := d.Link(context.Background(), &model.Object{ID: "f"}, model.LinkArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://download.example/file" || got.Expiration == nil || *got.Expiration <= 0 || *got.Expiration >= 10*time.Minute {
		t.Fatalf("unsafe link cache: %+v", got)
	}
}

func TestConcurrentExpiredTokenRefreshesOnce(t *testing.T) {
	var refreshes atomic.Int32
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/access_token" {
			refreshes.Add(1)
			fmt.Fprint(w, `{"token_type":"Bearer","access_token":"access-new","refresh_token":"refresh-new","expires_in":7200}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer access-new" {
			t.Error("stale bearer")
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	c.cfg.ExpiresAt = 0
	var saved Addition
	c.persist = func(a Addition) error { saved = a; return nil }
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if refreshes.Load() != 1 || saved.RefreshToken != "refresh-new" || saved.AccessToken != "access-new" {
		t.Fatalf("lost rotation: %d %+v", refreshes.Load(), saved)
	}
}

func TestPersistenceFailureDoesNotConsumeRefreshAgain(t *testing.T) {
	var refreshes atomic.Int32
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/access_token" {
			refreshes.Add(1)
			fmt.Fprint(w, `{"access_token":"access-new","refresh_token":"refresh-new","expires_in":7200}`)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	c.cfg.ExpiresAt = 0
	fail := true
	c.persist = func(a Addition) error {
		if fail {
			return errors.New("database unavailable")
		}
		if a.RefreshToken != "refresh-new" {
			t.Error("lost new refresh token")
		}
		return nil
	}
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err == nil {
		t.Fatal("save failure was hidden")
	}
	fail = false
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err != nil {
		t.Fatal(err)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("consumed token twice: %d", refreshes.Load())
	}
}

func TestAuthErrorRefreshesAndReplaysOnce(t *testing.T) {
	var attempts atomic.Int32
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/access_token" {
			fmt.Fprint(w, `{"access_token":"access-new","refresh_token":"refresh-new","expires_in":7200}`)
			return
		}
		attempts.Add(1)
		if r.Header.Get("Authorization") == "Bearer access-old" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"code":"AccessTokenExpired"}`)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("bad replay count: %d", attempts.Load())
	}
}

func TestWriteFailureIsNotRetriedOrLeaksBody(t *testing.T) {
	var calls atomic.Int32
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
		fmt.Fprint(w, `{"code":"ServerError","message":"secret refresh-old access-old"}`)
	})
	err := d.Remove(context.Background(), &model.Object{ID: "file"})
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "access-old") || calls.Load() != 1 {
		t.Fatalf("unsafe write failure: calls=%d err=%v", calls.Load(), err)
	}
}

func TestAsyncMoveWaitsForSuccess(t *testing.T) {
	var polls atomic.Int32
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/move") {
			fmt.Fprint(w, `{"file_id":"file","async_task_id":"task"}`)
			return
		}
		if polls.Add(1) == 1 {
			fmt.Fprint(w, `{"state":"Running"}`)
		} else {
			fmt.Fprint(w, `{"state":"Succeed"}`)
		}
	})
	if err := d.Move(context.Background(), &model.Object{ID: "file"}, &model.Object{ID: "dir", IsFolder: true}); err != nil {
		t.Fatal(err)
	}
	if polls.Load() != 2 {
		t.Fatalf("reported completion before task: %d", polls.Load())
	}
}

func TestAsyncFailureIsReported(t *testing.T) {
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/copy") {
			fmt.Fprint(w, `{"async_task_id":"task"}`)
		} else {
			fmt.Fprint(w, `{"state":"Failed"}`)
		}
	})
	if err := d.Copy(context.Background(), &model.Object{ID: "file"}, &model.Object{ID: "dir", IsFolder: true}); err == nil {
		t.Fatal("async failure hidden")
	}
}

func TestDropCancelsInFlightRequest(t *testing.T) {
	started := make(chan struct{})
	done := make(chan error, 1)
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	})
	go func() {
		_, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request not started")
	}
	if err := d.Drop(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled call succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("Drop did not cancel request")
	}
}

var _ driver.Driver = (*AliyunDriveOpen)(nil)

func TestMutationRejectsEmptySuccess(t *testing.T) {
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	if err := d.MakeDir(context.Background(), &model.Object{ID: "root"}, "folder"); err == nil {
		t.Fatal("empty mutation response reported success")
	}
}

func TestDropPreservesPendingCredentialsOnSaveFailure(t *testing.T) {
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	c.pending = true
	c.cfg.RefreshToken = "rotated"
	c.persist = func(Addition) error { return errors.New("offline") }
	if err := d.Drop(context.Background()); err == nil {
		t.Fatal("drop discarded unsaved token")
	}
	if d.state != c || c.cfg.RefreshToken != "rotated" {
		t.Fatal("lost pending credentials")
	}
	c.persist = func(Addition) error { return nil }
	if err := d.Drop(context.Background()); err != nil || d.state != nil {
		t.Fatalf("drop did not recover: %v", err)
	}
}

func TestExplicitRefreshThrottleCanRecover(t *testing.T) {
	attempts := 0
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/access_token" {
			attempts++
			if attempts == 1 {
				w.WriteHeader(429)
				fmt.Fprint(w, `{"code":"TooManyRequests"}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"new","refresh_token":"rotated","expires_in":7200}`)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	c.cfg.ExpiresAt = 0
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err == nil {
		t.Fatal("expected throttle")
	}
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err != nil {
		t.Fatalf("explicit throttle became permanent: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("wrong refresh count %d", attempts)
	}
}

func TestBasicMutationsUseExplicitScopeAndPolicies(t *testing.T) {
	cases := []struct {
		name, action string
		run          func(*AliyunDriveOpen) error
		want         map[string]interface{}
	}{
		{"mkdir", "create", func(d *AliyunDriveOpen) error {
			return d.MakeDir(context.Background(), &model.Object{ID: "parent"}, "目录")
		}, map[string]interface{}{"parent_file_id": "parent", "name": "目录", "type": "folder", "check_name_mode": "refuse"}},
		{"rename", "update", func(d *AliyunDriveOpen) error {
			return d.Rename(context.Background(), &model.Object{ID: "file"}, "new")
		}, map[string]interface{}{"file_id": "file", "name": "new", "check_name_mode": "refuse"}},
		{"copy", "copy", func(d *AliyunDriveOpen) error {
			return d.Copy(context.Background(), &model.Object{ID: "file"}, &model.Object{ID: "target"})
		}, map[string]interface{}{"file_id": "file", "to_parent_file_id": "target", "auto_rename": true}},
		{"trash", "recyclebin/trash", func(d *AliyunDriveOpen) error { return d.Remove(context.Background(), &model.Object{ID: "file"}) }, map[string]interface{}{"file_id": "file"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != fileAPI+tc.action {
					t.Errorf("wrong action %s", r.URL.Path)
				}
				var body map[string]interface{}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body["drive_id"] != "drive" {
					t.Error("wrong drive")
				}
				for k, v := range tc.want {
					if body[k] != v {
						t.Errorf("%s: got %v want %v", k, body[k], v)
					}
				}
				fmt.Fprint(w, `{"file_id":"result"}`)
			})
			if err := tc.run(d); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Errorf("mutation count %d", calls)
			}
		})
	}
}

func TestReadRetriesAreBounded(t *testing.T) {
	calls := 0
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(503)
		fmt.Fprint(w, `{"code":"ServiceUnavailable"}`)
	})
	if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err == nil || calls != 3 {
		t.Fatalf("retry bound: err=%v calls=%d", err, calls)
	}
}

func TestAmbiguousRefreshIsNotRepeated(t *testing.T) {
	calls := 0
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(503)
		fmt.Fprint(w, `{"code":"ServiceUnavailable"}`)
	})
	c.cfg.ExpiresAt = 0
	for i := 0; i < 2; i++ {
		if _, err := d.List(context.Background(), &model.Object{ID: "root"}, model.ListArgs{}); err == nil {
			t.Fatal("refresh error ignored")
		}
	}
	if calls != 1 {
		t.Fatalf("single-use refresh repeated %d times", calls)
	}
}

func TestStorageUpdateRejectsStaleCredentialsWithoutStoppingClient(t *testing.T) {
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	current := c.snapshot()
	submitted := current
	submitted.RefreshToken = "stale"
	raw, _ := json.Marshal(submitted)
	if _, err := d.PrepareStorageUpdate(context.Background(), string(raw)); err == nil {
		t.Error("stale credentials accepted")
	}
	if d.state != c || c.life.Err() != nil {
		t.Error("rejected update stopped live client")
	}
	current.RootFolderID = "new-root"
	raw, _ = json.Marshal(current)
	complete, err := d.PrepareStorageUpdate(context.Background(), string(raw))
	if err != nil {
		t.Fatal(err)
	}
	complete(true)
	if d.state != nil || c.life.Err() == nil {
		t.Error("accepted update did not stop old client")
	}
}

func TestPreparingUpdateKeepsClientUntilDatabaseSave(t *testing.T) {
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	current := c.snapshot()
	raw, _ := json.Marshal(current)
	complete, err := d.PrepareStorageUpdate(context.Background(), string(raw))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a failed database write; the old live client must survive.
	complete(false)
	if d.state != c || c.life.Err() != nil {
		t.Fatal("failed database save discarded client")
	}
	current.RefreshToken = "stale"
	raw, _ = json.Marshal(current)
	if _, err = d.PrepareStorageUpdate(context.Background(), string(raw)); err == nil {
		t.Fatal("failed save bypassed subsequent credential validation")
	}
}
