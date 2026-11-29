package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/model"
)

func TestRemoteBodyStallHasIdleDeadline(t *testing.T) {
	conf.Conf = conf.DefaultConfig()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "a")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := requestRangedHTTP(ctx, &model.Link{URL: server.URL}, 0, -1, 30*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	start := time.Now()
	_, err = io.ReadAll(res.Body)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("stalled response not interrupted by idle deadline: %v elapsed=%s", err, time.Since(start))
	}
}

func TestRemoteBodyActiveTransferOutlivesIdleWindow(t *testing.T) {
	conf.Conf = conf.DefaultConfig()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 6; i++ {
			fmt.Fprint(w, "a")
			w.(http.Flusher).Flush()
			time.Sleep(25 * time.Millisecond)
		}
	}))
	defer server.Close()
	res, err := requestRangedHTTP(context.Background(), &model.Link{URL: server.URL}, 0, -1, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || string(data) != "aaaaaa" {
		t.Fatalf("active download hit total deadline: %v bytes=%d", err, len(data))
	}
}
