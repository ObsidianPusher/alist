package aliyundrive_open

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	"github.com/alist-org/alist/v3/internal/stream"
	"github.com/alist-org/alist/v3/pkg/http_range"
	"github.com/alist-org/alist/v3/pkg/utils"
)

func TestDownloadCacheRejectsStoppedClient(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fileAPI+"list" {
			fmt.Fprint(w, `{"items":[{"file_id":"f","name":"file.bin","type":"file","size":1}]}`)
			return
		}
		fmt.Fprintf(w, `{"url":"https://download.example/file","method":"GET","expiration":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}
	d, old := testDriver(t, handler)
	d.Storage = model.Storage{MountPath: "/" + t.Name(), Status: op.WORK}
	first, _, err := op.Link(context.Background(), d, "/file.bin", model.LinkArgs{})
	if err != nil {
		t.Fatal(err)
	}
	cached, _, err := op.Link(context.Background(), d, "/file.bin", model.LinkArgs{})
	if err != nil || cached != first {
		t.Fatalf("live link was not cached: %v", err)
	}
	if err := old.close(); err != nil {
		t.Fatal(err)
	}
	replacement, _ := testDriver(t, handler)
	d.mu.Lock()
	d.state = replacement.state
	d.mu.Unlock()
	refreshed, _, err := op.Link(context.Background(), d, "/file.bin", model.LinkArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed == first {
		_, err := refreshed.RangeReadCloser.RangeRead(context.Background(), http_range.Range{Length: 1})
		t.Fatalf("reinitialized storage reused stopped client's cached link: %v", err)
	}
}

func TestDownloadConfiguredSerialChunks(t *testing.T) {
	conf.Conf = conf.DefaultConfig()
	data := bytes.Repeat([]byte("z"), 2*1024*1024+3)
	for i := range data {
		data[i] = byte(i/(1024*1024) + 1)
	}
	var ranges []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		rs, err := http_range.ParseRange(r.Header.Get("Range"), int64(len(data)))
		if err != nil || len(rs) != 1 {
			t.Error("missing valid Range")
			w.WriteHeader(400)
			return
		}
		rg := rs[0]
		w.Header().Set("Content-Range", rg.ContentRange(int64(len(data))))
		w.WriteHeader(206)
		_, _ = w.Write(data[rg.Start : rg.Start+rg.Length])
	}))
	defer server.Close()
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"url":"https://download.example/file","method":"GET","expiration":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})
	_ = json.Unmarshal([]byte(`{"part_size_mb":1,"download_task_concurrency":3}`), &c.cfg)
	link, err := d.Link(context.Background(), &model.Object{ID: "f", Size: int64(len(data))}, model.LinkArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if link.RangeReadCloser == nil {
		t.Fatal("download does not use configured chunk reader")
	}
	link.URL = server.URL
	defer link.RangeReadCloser.Close()
	rc, err := link.RangeReadCloser.RangeRead(context.Background(), http_range.Range{Length: -1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("download mismatch: %v", err)
	}
	want := []string{"bytes=0-1048575", "bytes=1048576-2097151", "bytes=2097152-2097154"}
	if !reflect.DeepEqual(ranges, want) {
		t.Fatalf("ranges=%v, want %v", ranges, want)
	}
}

func TestCanceledUploadInterruptsSourceReadAndReleasesSlot(t *testing.T) {
	reading := make(chan struct{})
	pipe, writer := io.Pipe()
	defer pipe.Close()
	defer writer.Close()
	var c *apiClient
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fileAPI+"create" {
			fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/part")
			return
		}
		w.WriteHeader(400)
	})
	c = client
	_ = json.Unmarshal([]byte(`{"upload_task_concurrency":1}`), &c.cfg)
	source := &stream.FileStream{Obj: &model.Object{Name: "blocked", Size: 1}, Reader: readNotify{Reader: pipe, reading: reading}, Ctx: context.Background()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := d.Put(ctx, &model.Object{ID: "root"}, source, nil); done <- err }()
	select {
	case <-reading:
	case <-time.After(time.Second):
		t.Fatal("source read never started")
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("cancel result=%v", err)
		}
	case <-time.After(time.Second):
		t.Error("cancel did not interrupt blocked source read")
		_ = writer.Close()
		<-done
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	_, err := d.Put(ctx2, &model.Object{ID: "root"}, uploadStream([]byte("x"), 1), nil)
	if err == context.DeadlineExceeded {
		t.Fatal("canceled upload retained slot")
	}
}

type readNotify struct {
	Reader  io.ReadCloser
	reading chan struct{}
}

func (r readNotify) Read(p []byte) (int, error) { close(r.reading); return r.Reader.Read(p) }
func (r readNotify) Close() error               { return r.Reader.Close() }

func TestRemoteUploadCancellation(t *testing.T) {
	for _, opened := range []bool{false, true} {
		for _, drop := range []bool{false, true} {
			t.Run(fmt.Sprintf("opened=%t/drop=%t", opened, drop), func(t *testing.T) {
				var c *apiClient
				d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q}]}`, c.base+"/part")
				})
				c = client
				pipe, writer := io.Pipe()
				defer writer.Close()
				defer pipe.Close()
				reading := make(chan struct{})
				link := &model.Link{RangeReadCloser: &model.RangeReadCloser{RangeReader: func(ctx context.Context, _ http_range.Range) (io.ReadCloser, error) {
					stop := context.AfterFunc(ctx, func() { _ = writer.CloseWithError(ctx.Err()) })
					r := io.MultiReader(bytes.NewReader([]byte("x")), readNotify{Reader: pipe, reading: reading})
					return utils.NewReadCloser(r, func() error { stop(); return pipe.Close() }), nil
				}}}
				source, err := stream.NewSeekableStream(stream.FileStream{Ctx: context.Background(), Obj: &model.Object{Name: "remote", Size: 2}}, link)
				if err != nil {
					t.Fatal(err)
				}
				defer source.Close()
				if opened {
					if _, err := source.Read(make([]byte, 1)); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan error, 1)
				go func() { _, err := d.Put(ctx, &model.Object{ID: "root"}, source, nil); done <- err }()
				select {
				case <-reading:
				case <-time.After(time.Second):
					t.Fatal("source read never started")
				}
				if drop {
					_ = d.Drop(context.Background())
				} else {
					cancel()
				}
				select {
				case err := <-done:
					if err != context.Canceled {
						t.Errorf("cancel result=%v", err)
					}
				case <-time.After(time.Second):
					t.Error("cancel did not interrupt remote source")
					_ = writer.Close()
					<-done
				}
			})
		}
	}
}

func TestUploadUsesConfiguredChunkSize(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 1024*1024+3)
	var c *apiClient
	var received []byte
	d, client := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case fileAPI + "create":
			var b struct {
				Parts []uploadPart `json:"part_info_list"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			if len(b.Parts) != 2 || b.Parts[0].Size != 1024*1024 || b.Parts[1].Size != 3 {
				t.Errorf("wrong configured parts: %+v", b.Parts)
				w.WriteHeader(400)
				return
			}
			fmt.Fprintf(w, `{"file_id":"f","upload_id":"u","part_info_list":[{"part_number":1,"upload_url":%q},{"part_number":2,"upload_url":%q}]}`, c.base+"/part", c.base+"/part")
		case "/part":
			b, _ := io.ReadAll(r.Body)
			received = append(received, b...)
		case fileAPI + "complete":
			fmt.Fprintf(w, `{"file_id":"f","name":"测试.bin","type":"file","size":%d}`, len(data))
		}
	})
	c = client
	_ = json.Unmarshal([]byte(`{"part_size_mb":1}`), &c.cfg)
	_, err := d.Put(context.Background(), &model.Object{ID: "root"}, uploadStream(data, int64(len(data))), nil)
	if err != nil || !bytes.Equal(received, data) {
		t.Fatalf("configured upload failed: %v", err)
	}
}

func TestDefaultUploadFileConcurrency(t *testing.T) {
	testUploadFileConcurrency(t, `{}`, 3)
}

func TestConfiguredUploadFileConcurrency(t *testing.T) {
	testUploadFileConcurrency(t, `{"upload_task_concurrency":1}`, 1)
}

func testUploadFileConcurrency(t *testing.T, config string, maximum int) {
	t.Helper()
	var active, peak atomic.Int32
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	defer close(release)
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		entered <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(400)
	})
	_ = json.Unmarshal([]byte(config), &c.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = d.Put(ctx, &model.Object{ID: "root"}, uploadStream([]byte("x"), 1), nil)
		}()
	}
	for i := 0; i < maximum; i++ {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("default did not allow three uploads")
		}
	}
	select {
	case <-entered:
		t.Error("more than three uploads started")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	wg.Wait()
	if peak.Load() != int32(maximum) {
		t.Fatalf("maximum active uploads=%d, want %d", peak.Load(), maximum)
	}
}

func TestDefaultDownloadFileConcurrency(t *testing.T) {
	testDownloadFileConcurrency(t, `{}`, 3)
}

func TestConfiguredDownloadFileConcurrency(t *testing.T) {
	testDownloadFileConcurrency(t, `{"download_task_concurrency":1}`, 1)
}

func testDownloadFileConcurrency(t *testing.T, config string, maximum int) {
	t.Helper()
	conf.Conf = conf.DefaultConfig()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-9/10")
		w.WriteHeader(206)
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer server.Close()
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"url":"https://download.example/file","method":"GET","expiration":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})
	_ = json.Unmarshal([]byte(config), &c.cfg)
	links := make([]*model.Link, 5)
	for i := range links {
		var err error
		links[i], err = d.Link(context.Background(), &model.Object{ID: fmt.Sprint(i), Size: 10}, model.LinkArgs{})
		if err != nil {
			t.Fatal(err)
		}
		links[i].URL = server.URL
		defer links[i].RangeReadCloser.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opened := make(chan struct{}, 5)
	var wg sync.WaitGroup
	for _, link := range links {
		wg.Add(1)
		go func(link *model.Link) {
			defer wg.Done()
			rc, err := link.RangeReadCloser.RangeRead(ctx, http_range.Range{Length: -1})
			if err != nil {
				return
			}
			opened <- struct{}{}
			<-ctx.Done()
			_ = rc.Close()
		}(link)
	}
	for i := 0; i < maximum; i++ {
		select {
		case <-opened:
		case <-ctx.Done():
			t.Fatal("default did not allow three downloads")
		}
	}
	select {
	case <-opened:
		t.Error("more than three file streams acquired slots")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	wg.Wait()
}

func TestTransferConfigurationDefaultsAndBounds(t *testing.T) {
	a := Addition{}
	if err := a.normalizeTransfers(); err != nil || a.PartSizeMB != 16 || a.DownloadTaskConcurrency != 3 || a.UploadTaskConcurrency != 3 {
		t.Fatalf("wrong defaults: %+v %v", a, err)
	}
	for _, config := range []string{`{"part_size_mb":-1}`, `{"part_size_mb":65}`, `{"download_task_concurrency":-1}`, `{"download_task_concurrency":17}`, `{"upload_task_concurrency":-1}`, `{"upload_task_concurrency":17}`} {
		t.Run(config, func(t *testing.T) {
			var a Addition
			_ = json.Unmarshal([]byte(config), &a)
			if a.normalizeTransfers() == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
}

func TestDownloadRejectsInvalidChunksAndReleasesSlots(t *testing.T) {
	conf.Conf = conf.DefaultConfig()
	for _, tc := range []struct {
		name         string
		status       int
		contentRange string
		body         string
	}{
		{"ignored-range", 200, "", "0123456789"},
		{"wrong-offset", 206, "bytes 1-2/10", "12"},
		{"short-body", 206, "bytes 0-1/10", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Range", tc.contentRange)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"url":"https://download.example/file","method":"GET","expiration":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			})
			_ = json.Unmarshal([]byte(`{"download_task_concurrency":1}`), &c.cfg)
			link, err := d.Link(context.Background(), &model.Object{ID: "f", Size: 10}, model.LinkArgs{})
			if err != nil {
				t.Fatal(err)
			}
			link.URL = server.URL
			defer link.RangeReadCloser.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			for i := 0; i < 2; i++ {
				rc, err := link.RangeReadCloser.RangeRead(ctx, http_range.Range{Start: 0, Length: 2})
				if err != nil {
					t.Fatal("slot leaked after failure:", err)
				}
				_, err = io.ReadAll(rc)
				_ = rc.Close()
				if err == nil {
					t.Fatal("invalid chunk accepted")
				}
			}
		})
	}
}

func TestDownloadLinkCloseReleasesFileSlot(t *testing.T) {
	conf.Conf = conf.DefaultConfig()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-9/10")
		w.WriteHeader(206)
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer server.Close()
	d, c := testDriver(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"url":"https://download.example/file","method":"GET","expiration":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})
	_ = json.Unmarshal([]byte(`{"download_task_concurrency":1}`), &c.cfg)
	first, _ := d.Link(context.Background(), &model.Object{ID: "first", Size: 10}, model.LinkArgs{})
	first.URL = server.URL
	rc, err := first.RangeReadCloser.RangeRead(context.Background(), http_range.Range{Length: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	_ = first.RangeReadCloser.Close()
	ctxReuse, cancelReuse := context.WithTimeout(context.Background(), time.Second)
	defer cancelReuse()
	reused, err := first.RangeReadCloser.RangeRead(ctxReuse, http_range.Range{Length: -1})
	if err != nil {
		t.Fatalf("cached link cannot be reused after Close: %v", err)
	}
	_, err = io.ReadAll(reused)
	_ = reused.Close()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := d.Link(context.Background(), &model.Object{ID: "second", Size: 10}, model.LinkArgs{})
	second.URL = server.URL
	defer second.RangeReadCloser.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rc2, err := second.RangeReadCloser.RangeRead(ctx, http_range.Range{Length: -1})
	if err != nil {
		t.Fatalf("link Close did not free slot: %v", err)
	}
	defer rc2.Close()
}
