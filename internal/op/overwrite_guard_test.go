package op_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	"github.com/alist-org/alist/v3/internal/stream"
)

type guardedStorage struct {
	model.Storage
	removed, uploaded bool
}

func (*guardedStorage) Config() driver.Config {
	return driver.Config{Name: "OverwriteGuardTest", DefaultRoot: "/"}
}
func (*guardedStorage) GetAddition() driver.Additional { return &struct{}{} }
func (*guardedStorage) Init(context.Context) error     { return nil }
func (*guardedStorage) Drop(context.Context) error     { return nil }
func (*guardedStorage) GetRoot(context.Context) (model.Obj, error) {
	return &model.Object{ID: "root", Name: "/", IsFolder: true}, nil
}
func (*guardedStorage) Get(context.Context, string) (model.Obj, error) {
	return &model.Object{ID: "old", Name: "exists", Size: 0}, nil
}
func (*guardedStorage) List(context.Context, model.Obj, model.ListArgs) ([]model.Obj, error) {
	return nil, nil
}
func (*guardedStorage) Link(context.Context, model.Obj, model.LinkArgs) (*model.Link, error) {
	return nil, nil
}
func (d *guardedStorage) Remove(context.Context, model.Obj) error { d.removed = true; return nil }
func (d *guardedStorage) Put(context.Context, model.Obj, model.FileStreamer, driver.UpdateProgress) error {
	d.uploaded = true
	return nil
}
func (*guardedStorage) CheckOverwrite(context.Context, model.Obj) error {
	return errors.New("overwrite protected")
}

func TestUploadGuardRunsBeforeDeletingEmptyDestination(t *testing.T) {
	d := &guardedStorage{Storage: model.Storage{ID: 987654, MountPath: "/overwrite-guard-test"}}
	s := &stream.FileStream{Obj: &model.Object{Name: "exists", Size: 3}, Reader: strings.NewReader("new")}
	err := op.Put(context.Background(), d, "/", s, nil)
	if err == nil || !strings.Contains(err.Error(), "overwrite protected") || d.removed || d.uploaded {
		t.Fatalf("guard was too late: err=%v removed=%v uploaded=%v", err, d.removed, d.uploaded)
	}
}
