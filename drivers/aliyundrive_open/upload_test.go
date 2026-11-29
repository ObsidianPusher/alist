package aliyundrive_open

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
)

func uploadStream(data []byte, size int64) *stream.FileStream {
	return &stream.FileStream{Obj: &model.Object{Name: "测试.bin", Size: size}, Reader: bytes.NewReader(data), Ctx: context.Background()}
}

func TestUploadSendsExactPartsBeforeComplete(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 16*1024*1024+3)
	var got []byte
	var parts int
	complete := false
	var c *apiClient
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"):
			var b struct {
				Name  string `json:"name"`
				Mode  string `json:"check_name_mode"`
				Parts []struct {
					Number int   `json:"part_number"`
					Size   int64 `json:"part_size"`
				} `json:"part_info_list"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b.Name != "测试.bin" || b.Mode != "refuse" || len(b.Parts) != 2 || b.Parts[0].Size != 16*1024*1024 || b.Parts[1].Size != 3 {
				t.Errorf("wrong upload layout: %+v", b)
			}
			fmt.Fprintf(w, `{"file_id":"file","upload_id":"upload","part_info_list":[{"part_number":1,"upload_url":%q},{"part_number":2,"upload_url":%q}]}`, c.base+"/part/1", c.base+"/part/2")
		case strings.HasPrefix(r.URL.Path, "/part/"):
			if r.Method != "PUT" || r.Header.Get("Authorization") != "" {
				t.Error("signed upload leaked OAuth or used wrong method")
			}
			part, _ := io.ReadAll(r.Body)
			parts++
			got = append(got, part...)
			want := 16 * 1024 * 1024
			if parts == 2 {
				want = 3
			}
			if len(part) != want || r.ContentLength != int64(want) {
				t.Errorf("incorrect part body size: %d / %d", len(part), r.ContentLength)
			}
			w.Header().Set("ETag", strconv.Itoa(parts))
			w.WriteHeader(200)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			complete = true
			if parts != 2 {
				t.Error("completed before all parts")
			}
			fmt.Fprint(w, `{"file_id":"file","name":"测试.bin","type":"file","size":16777219}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	c = client
	obj, err := d.Put(context.Background(), &model.Object{ID: "root", IsFolder: true}, uploadStream(data, int64(len(data))), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !complete || obj.GetID() != "file" || !bytes.Equal(got, data) {
		t.Fatal("uploaded content/complete mismatch")
	}
}

func TestFailedPartNeverCompletes(t *testing.T) {
	complete := false
	puts := 0
	var c *apiClient
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"):
			fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/part")
		case r.URL.Path == "/part":
			puts++
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(500)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			complete = true
			fmt.Fprint(w, `{}`)
		}
	})
	c = client
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, uploadStream([]byte("abc"), 3), nil)
	if err == nil || complete || puts != 1 {
		t.Fatalf("failed part finalized/retried: err=%v complete=%v puts=%d", err, complete, puts)
	}
}

func TestShortStreamNeverCompletes(t *testing.T) {
	complete := false
	var c *apiClient
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"):
			fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/part")
		case r.URL.Path == "/part":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(200)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			complete = true
			fmt.Fprint(w, `{}`)
		}
	})
	c = client
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, uploadStream([]byte("a"), 3), nil)
	if err == nil || complete {
		t.Fatalf("short source finalized: %v", err)
	}
}

func TestUploadRejectsMissingPartURL(t *testing.T) {
	complete := false
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/create") {
			fmt.Fprint(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1}]}`)
		} else {
			complete = true
			fmt.Fprint(w, `{}`)
		}
	})
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, uploadStream([]byte("abc"), 3), nil)
	if err == nil || complete {
		t.Fatalf("invalid upload session accepted: %v", err)
	}
}

func TestUploadRejectsExistingObject(t *testing.T) {
	called := false
	d, _ := testDriver(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	s := uploadStream([]byte("new"), 3)
	s.SetExist(&model.Object{ID: "old", Name: "测试.bin"})
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, s, nil)
	if err == nil || called {
		t.Fatal("overwrite was not rejected before remote mutation")
	}
}

func TestUploadRenewsExpiredSignedURL(t *testing.T) {
	var c *apiClient
	renewed, completed := false, false
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"):
			fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/expired")
		case r.URL.Path == "/expired":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(403)
		case strings.HasSuffix(r.URL.Path, "/getUploadUrl"):
			renewed = true
			fmt.Fprintf(w, `{"part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/renewed")
		case r.URL.Path == "/renewed":
			data, _ := io.ReadAll(r.Body)
			if string(data) != "abc" || r.Header.Get("Authorization") != "" {
				t.Error("invalid replay")
			}
			w.WriteHeader(200)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			completed = true
			fmt.Fprint(w, `{"file_id":"f","name":"测试.bin","type":"file","size":3}`)
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	})
	c = client
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, uploadStream([]byte("abc"), 3), nil)
	if err != nil || !renewed || !completed {
		t.Fatalf("renew failed: %v", err)
	}
}

func TestEmptyUploadCompletesAndReportsProgress(t *testing.T) {
	var c *apiClient
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"):
			fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/part")
		case r.URL.Path == "/part":
			data, _ := io.ReadAll(r.Body)
			if len(data) != 0 {
				t.Error("empty file sent data")
			}
			w.WriteHeader(200)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			fmt.Fprint(w, `{"file_id":"f","name":"测试.bin","type":"file","size":0}`)
		}
	})
	c = client
	last := float64(0)
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, uploadStream(nil, 0), func(p float64) { last = p })
	if err != nil || last != 100 {
		t.Fatalf("empty upload failed: %v progress=%v", err, last)
	}
}
