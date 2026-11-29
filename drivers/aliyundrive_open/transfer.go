package aliyundrive_open

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/stream"
	"github.com/alist-org/alist/v3/pkg/http_range"
	"github.com/alist-org/alist/v3/pkg/utils"
)

func (a *Addition) normalizeTransfers() error {
	if a.PartSizeMB == 0 {
		a.PartSizeMB = 16
	}
	if a.DownloadTaskConcurrency == 0 {
		a.DownloadTaskConcurrency = 3
	}
	if a.UploadTaskConcurrency == 0 {
		a.UploadTaskConcurrency = 3
	}
	if a.PartSizeMB < 1 || a.PartSizeMB > 64 || a.DownloadTaskConcurrency < 1 || a.DownloadTaskConcurrency > 16 || a.UploadTaskConcurrency < 1 || a.UploadTaskConcurrency > 16 {
		return errors.New("AliyunDriveOpen: part_size_mb must be 1..64 and download/upload_task_concurrency must be 1..16")
	}
	return nil
}

func (c *apiClient) transferSettings() (Addition, chan struct{}, chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.cfg
	if err := a.normalizeTransfers(); err != nil {
		return a, nil, nil, err
	}
	if c.downloadSlots == nil {
		c.downloadSlots = make(chan struct{}, a.DownloadTaskConcurrency)
	}
	if c.uploadSlots == nil {
		c.uploadSlots = make(chan struct{}, a.UploadTaskConcurrency)
	}
	return a, c.downloadSlots, c.uploadSlots, nil
}

func (c *apiClient) transferContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.life, cancel)
	if c.life.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

func acquireTransfer(ctx context.Context, slots chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case slots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-slots
			return err
		}
		return nil
	}
}

func (c *apiClient) configureDownload(link *model.Link, fileID string, size int64) error {
	cfg, slots, _, err := c.transferSettings()
	if err != nil {
		return err
	}
	partSize := int64(cfg.PartSizeMB) * 1024 * 1024
	link.CacheContext = c.life
	link.Concurrency, link.PartSize = 1, int(partSize)
	fileSlot := make(chan struct{}, 1)
	expires := time.Now().Add(*link.Expiration)
	ranges := &downloadRanges{}
	ranges.life, ranges.cancel = context.WithCancel(context.Background())
	ranges.open = func(ctx, linkLife context.Context, r http_range.Range) (io.ReadCloser, error) {
		if r.Start < 0 || r.Start > size || r.Length < -1 {
			return nil, http_range.ErrInvalid
		}
		if r.Length == -1 {
			r.Length = size - r.Start
		}
		if r.Length > size-r.Start {
			return nil, http_range.ErrInvalid
		}
		ctx, cancel := c.transferContext(ctx)
		stopLink := context.AfterFunc(linkLife, cancel)
		if linkLife.Err() != nil {
			cancel()
		}
		cancelTransfer := func() { stopLink(); cancel() }
		if err := acquireTransfer(ctx, fileSlot); err != nil {
			cancelTransfer()
			return nil, err
		}
		if err := acquireTransfer(ctx, slots); err != nil {
			<-fileSlot
			cancelTransfer()
			return nil, err
		}
		reader, writer := io.Pipe()
		stop := context.AfterFunc(ctx, func() { _ = reader.CloseWithError(ctx.Err()) })
		go func() {
			defer func() { stop(); cancelTransfer(); <-slots; <-fileSlot }()
			current, deadline := link, expires
			var err error
			for left, offset := r.Length, r.Start; left > 0; {
				if time.Now().After(deadline) {
					current, err = c.downloadLink(ctx, fileID)
					if err != nil {
						break
					}
					deadline = time.Now().Add(*current.Expiration)
				}
				n := min(left, partSize)
				if err = copyDownloadPart(ctx, writer, current, offset, n, size); err != nil {
					break
				}
				offset += n
				left -= n
			}
			_ = writer.CloseWithError(err)
		}()
		return utils.NewReadCloser(reader, func() error { cancel(); return reader.Close() }), nil
	}
	link.RangeReadCloser = ranges
	return nil
}

// Links may be closed while a consumer is opening a range or waiting for a slot.
type downloadRanges struct {
	utils.Closers
	mu     sync.Mutex
	life   context.Context
	cancel context.CancelFunc
	open   func(context.Context, context.Context, http_range.Range) (io.ReadCloser, error)
}

func (r *downloadRanges) RangeRead(ctx context.Context, rg http_range.Range) (io.ReadCloser, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	life := r.life
	r.mu.Unlock()
	rc, err := r.open(ctx, life, rg)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if life != r.life {
		_ = rc.Close()
		return nil, context.Canceled
	}
	r.Closers.Add(rc)
	return rc, nil
}

func (r *downloadRanges) Close() error {
	r.mu.Lock()
	closers := r.Closers
	r.Closers = utils.EmptyClosers()
	cancel := r.cancel
	r.life, r.cancel = context.WithCancel(context.Background())
	r.mu.Unlock()
	cancel()
	return closers.Close()
}

func (r *downloadRanges) Add(c io.Closer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Closers.Add(c)
}

func (r *downloadRanges) AddClosers(c utils.Closers) { r.Add(&c) }
func (r *downloadRanges) GetClosers() utils.Closers {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Closers.GetClosers()
}

func copyDownloadPart(ctx context.Context, dst io.Writer, link *model.Link, offset, length, size int64) error {
	resp, err := stream.RequestRangedHttp(ctx, link, offset, length)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The shared HTTP helper may include a signed URL in its error.
		return errors.New("AliyunDriveOpen: download chunk request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPartialContent {
		start, end, err := http_range.ParseContentRange(resp.Header.Get("Content-Range"))
		if err != nil || start != offset || end != offset+length-1 {
			return errors.New("AliyunDriveOpen: download chunk range mismatch")
		}
	} else if resp.StatusCode != http.StatusOK || offset != 0 || length != size {
		return errors.New("AliyunDriveOpen: server did not honor download chunk range")
	}
	_, err = utils.CopyWithBufferN(dst, resp.Body, length)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
