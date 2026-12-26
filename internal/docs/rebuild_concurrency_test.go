package docs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/drivers/local"
	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
	"github.com/stretchr/testify/require"
)

type rebuildBarrierKey struct{}

// Pause at the storage metadata lookup between reading and indexing a document.
type rebuildBarrierObject struct {
	model.Obj
	entered chan struct{}
	resume  <-chan struct{}
}

func (o *rebuildBarrierObject) ModTime() time.Time {
	close(o.entered)
	<-o.resume
	return o.Obj.ModTime()
}

type rebuildBarrierDriver struct {
	local.Local
	entered chan struct{}
	resume  <-chan struct{}
}

func (d *rebuildBarrierDriver) Config() driver.Config {
	cfg := d.Local.Config()
	cfg.LocalSort = false
	return cfg
}

func (d *rebuildBarrierDriver) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	files, err := d.Local.List(ctx, dir, args)
	if ctx.Value(rebuildBarrierKey{}) == true {
		for i, obj := range files {
			if obj.GetName() == "README.md" {
				files[i] = &rebuildBarrierObject{Obj: obj, entered: d.entered, resume: d.resume}
			}
		}
	}
	return files, err
}

func TestRebuildKeepsConcurrentEditSearchable(t *testing.T) {
	svc := setupListService(t)
	ctx := context.Background()
	original, err := op.GetStorageByMountPath(svc.config.DocsRoot)
	require.NoError(t, err)
	constructor, err := op.GetDriver("Local")
	require.NoError(t, err)
	entered, resume := make(chan struct{}), make(chan struct{})
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	defer release()
	op.RegisterDriver(func() driver.Driver {
		return &rebuildBarrierDriver{entered: entered, resume: resume}
	})
	mount := svc.config.DocsRoot + "-barrier"
	_, err = op.CreateStorage(ctx, model.Storage{MountPath: mount, Driver: "Local", Addition: original.GetStorage().Addition})
	op.RegisterDriver(constructor)
	require.NoError(t, err)
	svc.config.DocsRoot = mount
	before, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	rebuilt := make(chan error, 1)
	go func() { rebuilt <- svc.Rebuild(context.WithValue(ctx, rebuildBarrierKey{}, true)) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("rebuild did not reach the storage barrier")
	}
	updated := make(chan error, 1)
	go func() {
		_, err := svc.Update(ctx, "README.md", "replacementneedle", &before.Revision)
		updated <- err
	}()
	var updateErr error
	select {
	case updateErr = <-updated:
		release()
	case <-time.After(time.Second):
		// Correct serialization lets the edit proceed once rebuild publishes.
		release()
		updateErr = <-updated
	}
	require.NoError(t, updateErr)
	require.NoError(t, <-rebuilt)
	read, err := svc.Read(ctx, "README.md", 0, 0)
	require.NoError(t, err)
	require.Equal(t, "replacementneedle", read.Content)
	hits, err := svc.Query("replacementneedle", "", "all", 1, 100)
	require.NoError(t, err)
	require.Len(t, hits.Results, 1, "the successful edit must remain searchable after rebuild")
}
