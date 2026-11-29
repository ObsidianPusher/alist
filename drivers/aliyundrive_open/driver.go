package aliyundrive_open

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/alist-org/alist/v3/internal/model"
)

func (d *AliyunDriveOpen) client() (*apiClient, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.state == nil {
		return nil, errors.New("AliyunDriveOpen: storage is not initialized")
	}
	return d.state, nil
}

func (d *AliyunDriveOpen) GetRoot(ctx context.Context) (model.Obj, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	return c.root, nil
}

func (d *AliyunDriveOpen) List(ctx context.Context, dir model.Obj, _ model.ListArgs) ([]model.Obj, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	var items []model.Obj
	marker := ""
	seen := map[string]bool{}
	for {
		var page struct {
			Items []file `json:"items"`
			Next  string `json:"next_marker"`
		}
		err = c.call(ctx, fileAPI+"list", map[string]interface{}{"drive_id": c.driveID, "parent_file_id": dir.GetID(), "limit": 100, "marker": marker, "order_by": "name", "order_direction": "ASC"}, &page, true)
		if err != nil {
			return nil, err
		}
		for _, f := range page.Items {
			obj, err := f.object()
			if err != nil {
				return nil, err
			}
			items = append(items, obj)
		}
		if page.Next == "" {
			return items, nil
		}
		if seen[page.Next] {
			return nil, errors.New("AliyunDriveOpen: repeated pagination marker")
		}
		seen[page.Next] = true
		marker = page.Next
	}
}

func (d *AliyunDriveOpen) Link(ctx context.Context, obj model.Obj, _ model.LinkArgs) (*model.Link, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	link, err := c.downloadLink(ctx, obj.GetID())
	if err != nil {
		return nil, err
	}
	if err = c.configureDownload(link, obj.GetID(), obj.GetSize()); err != nil {
		return nil, err
	}
	return link, nil
}

func (c *apiClient) downloadLink(ctx context.Context, fileID string) (*model.Link, error) {
	var link struct {
		URL        string    `json:"url"`
		Method     string    `json:"method"`
		Expiration time.Time `json:"expiration"`
	}
	if err := c.call(ctx, fileAPI+"getDownloadUrl", map[string]interface{}{"drive_id": c.driveID, "file_id": fileID, "expire_sec": 900}, &link, true); err != nil {
		return nil, err
	}
	parsed, err := url.Parse(link.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || link.Method != "GET" {
		return nil, errors.New("AliyunDriveOpen: invalid download response")
	}
	ttl := time.Until(link.Expiration) - 30*time.Second
	if ttl <= 0 {
		return nil, errors.New("AliyunDriveOpen: download URL is expired")
	}
	return &model.Link{URL: link.URL, Expiration: &ttl}, nil
}

func (c *apiClient) mutation(ctx context.Context, action string, body map[string]interface{}) error {
	body["drive_id"] = c.driveID
	var result struct {
		Task string `json:"async_task_id"`
		ID   string `json:"file_id"`
	}
	if err := c.call(ctx, fileAPI+action, body, &result, false); err != nil {
		return err
	}
	if result.Task == "" {
		if result.ID == "" {
			return errors.New("AliyunDriveOpen: invalid mutation response")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		var task struct {
			State string `json:"state"`
		}
		if err := c.call(ctx, fileAPI+"async_task/get", map[string]string{"async_task_id": result.Task}, &task, true); err != nil {
			return fmt.Errorf("AliyunDriveOpen: async task %s outcome unconfirmed: %w", result.Task, err)
		}
		switch task.State {
		case "Succeed":
			return nil
		case "Failed":
			return errors.New("AliyunDriveOpen: asynchronous file operation failed")
		case "Running":
			if err := wait(ctx, 500*time.Millisecond); err != nil {
				return fmt.Errorf("AliyunDriveOpen: async task %s outcome unconfirmed: %w", result.Task, err)
			}
		default:
			return errors.New("AliyunDriveOpen: unknown asynchronous task state")
		}
	}
}

func (d *AliyunDriveOpen) MakeDir(ctx context.Context, parent model.Obj, name string) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	return c.mutation(ctx, "create", map[string]interface{}{"parent_file_id": parent.GetID(), "name": name, "type": "folder", "check_name_mode": "refuse"})
}

func (d *AliyunDriveOpen) Rename(ctx context.Context, obj model.Obj, name string) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	return c.mutation(ctx, "update", map[string]interface{}{"file_id": obj.GetID(), "name": name, "check_name_mode": "refuse"})
}

func (d *AliyunDriveOpen) Move(ctx context.Context, obj, dst model.Obj) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	return c.mutation(ctx, "move", map[string]interface{}{"file_id": obj.GetID(), "to_parent_file_id": dst.GetID(), "check_name_mode": "refuse"})
}

func (d *AliyunDriveOpen) Copy(ctx context.Context, obj, dst model.Obj) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	return c.mutation(ctx, "copy", map[string]interface{}{"file_id": obj.GetID(), "to_parent_file_id": dst.GetID(), "auto_rename": true})
}

func (d *AliyunDriveOpen) Remove(ctx context.Context, obj model.Obj) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	return c.mutation(ctx, "recyclebin/trash", map[string]interface{}{"file_id": obj.GetID()})
}
