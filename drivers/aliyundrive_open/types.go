package aliyundrive_open

import (
	"errors"
	"time"

	"github.com/alist-org/alist/v3/internal/model"
)

type file struct {
	ID       string    `json:"file_id"`
	Name     string    `json:"name"`
	Type     string    `json:"type"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"updated_at"`
	Created  time.Time `json:"created_at"`
}

func (f file) object() (*model.Object, error) {
	if f.ID == "" || f.Name == "" || (f.Type != "file" && f.Type != "folder") || f.Size < 0 {
		return nil, errors.New("AliyunDriveOpen: incomplete file metadata")
	}
	return &model.Object{ID: f.ID, Name: f.Name, IsFolder: f.Type == "folder", Size: f.Size, Modified: f.Modified, Ctime: f.Created}, nil
}
