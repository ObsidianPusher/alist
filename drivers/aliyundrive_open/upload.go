package aliyundrive_open

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	streamio "github.com/alist-org/alist/v3/internal/stream"
	"github.com/alist-org/alist/v3/pkg/utils"
)

type uploadPart struct {
	Number int    `json:"part_number"`
	Size   int64  `json:"part_size"`
	URL    string `json:"upload_url,omitempty"`
}

func (*AliyunDriveOpen) CheckOverwrite(context.Context, model.Obj) error {
	return errors.New("AliyunDriveOpen: overwriting existing files is unsupported; rename or remove the destination first")
}

func validSignedURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func (c *apiClient) putPart(ctx context.Context, address string, data []byte) (int, error) {
	if !validSignedURL(address) {
		return 0, errors.New("AliyunDriveOpen: invalid upload URL")
	}
	ctx, cancel := c.bound(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, address, bytes.NewReader(data))
	if err != nil {
		return 0, errors.New("AliyunDriveOpen: invalid upload URL")
	}
	// Signed storage requests must not carry the API bearer token or Content-Type.
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errTransport
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("AliyunDriveOpen: part upload failed (HTTP %d)", res.StatusCode)
	}
	return res.StatusCode, nil
}

func (d *AliyunDriveOpen) Put(ctx context.Context, parent model.Obj, stream model.FileStreamer, progress driver.UpdateProgress) (model.Obj, error) {
	if stream.GetExist() != nil {
		return nil, d.CheckOverwrite(ctx, stream.GetExist())
	}
	size := stream.GetSize()
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	cfg, _, uploads, err := c.transferSettings()
	if err != nil {
		return nil, err
	}
	partSize := int64(cfg.PartSizeMB) * 1024 * 1024
	if size < 0 || size > partSize*10000 || stream.GetName() == "" {
		return nil, errors.New("AliyunDriveOpen: invalid upload name or size (maximum 10000 configured parts)")
	}
	ctx, cancel := c.transferContext(ctx)
	defer cancel()
	if err = acquireTransfer(ctx, uploads); err != nil {
		return nil, err
	}
	defer func() { <-uploads }()
	reader, finishRead := uploadReader(ctx, stream)
	defer finishRead()
	count := int((size + partSize - 1) / partSize)
	if count == 0 {
		count = 1
	}
	parts := make([]uploadPart, count)
	for i := range parts {
		n := partSize
		if remaining := size - int64(i)*partSize; remaining < n {
			n = remaining
		}
		parts[i] = uploadPart{Number: i + 1, Size: n}
	}
	var session struct {
		FileID   string       `json:"file_id"`
		UploadID string       `json:"upload_id"`
		Parts    []uploadPart `json:"part_info_list"`
	}
	if err = c.call(ctx, fileAPI+"create", map[string]interface{}{"drive_id": c.driveID, "parent_file_id": parent.GetID(), "name": stream.GetName(), "type": "file", "size": size, "check_name_mode": "refuse", "part_info_list": parts}, &session, false); err != nil {
		return nil, err
	}
	if session.FileID == "" || session.UploadID == "" || len(session.Parts) != count {
		return nil, errors.New("AliyunDriveOpen: invalid upload session")
	}
	urls := make(map[int]string, count)
	for _, p := range session.Parts {
		if p.Number < 1 || p.Number > count || urls[p.Number] != "" || !validSignedURL(p.URL) {
			return nil, errors.New("AliyunDriveOpen: invalid upload parts")
		}
		urls[p.Number] = p.URL
	}
	var done int64
	buffer := make([]byte, min(size, partSize))
	for _, p := range parts {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		data := buffer[:int(p.Size)]
		if _, err = io.ReadFull(reader, data); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("AliyunDriveOpen: upload source is shorter than declared size")
		}
		status, putErr := c.putPart(ctx, urls[p.Number], data)
		if status == http.StatusForbidden {
			var refreshed struct {
				Parts []uploadPart `json:"part_info_list"`
			}
			if err = c.call(ctx, fileAPI+"getUploadUrl", map[string]interface{}{"drive_id": c.driveID, "file_id": session.FileID, "upload_id": session.UploadID, "part_info_list": []uploadPart{p}}, &refreshed, true); err != nil {
				return nil, err
			}
			if len(refreshed.Parts) != 1 || refreshed.Parts[0].Number != p.Number {
				return nil, errors.New("AliyunDriveOpen: invalid renewed upload part")
			}
			_, putErr = c.putPart(ctx, refreshed.Parts[0].URL, data)
		}
		if putErr != nil {
			return nil, putErr
		}
		done += p.Size
		if progress != nil && size > 0 {
			progress(float64(done) / float64(size) * 99)
		}
	}
	var completed file
	if err = c.call(ctx, fileAPI+"complete", map[string]string{"drive_id": c.driveID, "file_id": session.FileID, "upload_id": session.UploadID}, &completed, false); err != nil {
		return nil, err
	}
	obj, err := completed.object()
	if err != nil {
		return nil, err
	}
	if obj.GetID() != session.FileID || obj.IsDir() || obj.GetSize() != size {
		return nil, errors.New("AliyunDriveOpen: invalid completed upload")
	}
	if progress != nil {
		progress(100)
	}
	return obj, nil
}

// Interrupt owned source I/O without concurrently clearing FileStream fields.
func uploadReader(ctx context.Context, source model.FileStreamer) (io.Reader, func()) {
	var reader io.Reader = source
	var closer io.Closer = source
	finish := func() {}
	switch s := source.(type) {
	case *streamio.FileStream:
		reader = s.Reader
		closer, _ = reader.(io.Closer)
	case *streamio.SeekableStream:
		if s.Reader == nil {
			// Bind lazy remote opens to the upload/storage cancellation context.
			copy := *s
			copy.Ctx = ctx
			copy.Closers = utils.EmptyClosers()
			return &copy, func() { _ = copy.Close() }
		}
		reader = s.Reader
		closers := s.GetClosers()
		if rc, ok := reader.(io.Closer); ok {
			closers.Add(rc)
		}
		closer = &closers
	}
	if closer == nil {
		return reader, finish
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); _ = closer.Close() })
	return reader, func() {
		if !stop() {
			<-done
		}
	}
}
