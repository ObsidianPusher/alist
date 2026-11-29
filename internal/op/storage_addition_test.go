package op_test

import (
	"context"
	"errors"
	"github.com/alist-org/alist/v3/internal/driver"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
)

func TestSaveDriverAdditionPreservesStorageAndRejectsStaleConfig(t *testing.T) {
	s := model.Storage{MountPath: "/addition-cas-test", Driver: "Local", Remark: "keep", Addition: `{"token":"old"}`}
	if err := db.CreateStorage(&s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.DeleteStorageById(s.ID) })
	next, err := op.SaveDriverStorageAddition(s.ID, s.Addition, map[string]string{"token": "new"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.GetStorageById(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Addition != `{"token":"new"}` || got.Remark != "keep" || got.MountPath != "/addition-cas-test" {
		t.Fatalf("clobbered storage: %+v", got)
	}
	if _, err = op.SaveDriverStorageAddition(s.ID, s.Addition, map[string]string{"token": "stale"}); err == nil {
		t.Fatal("stale addition overwrote current config")
	}
	if _, err = op.SaveDriverStorageAddition(s.ID, next, map[string]string{"token": "new"}); err != nil {
		t.Fatalf("unchanged save rejected: %v", err)
	}
	got, _ = db.GetStorageById(s.ID)
	if got.Addition != next {
		t.Fatal("stale write changed token")
	}
}

type managedAdditionStorage struct {
	guardedStorage
	addition struct {
		Token string `json:"token"`
	}
	onInit, onDrop func() error
}

func (*managedAdditionStorage) Config() driver.Config            { return driver.Config{Name: "AliyunDriveOpen"} }
func (d *managedAdditionStorage) GetAddition() driver.Additional { return &d.addition }
func (d *managedAdditionStorage) Init(context.Context) error {
	if d.onInit != nil {
		return d.onInit()
	}
	return nil
}
func (d *managedAdditionStorage) Drop(context.Context) error {
	if d.onDrop != nil {
		return d.onDrop()
	}
	return nil
}
func (*managedAdditionStorage) SaveAddition() error { return nil }

func TestManagedAdditionSurvivesInitializationAndDisable(t *testing.T) {
	constructor, err := op.GetDriver("AliyunDriveOpen")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { op.RegisterDriver(constructor) })
	s := model.Storage{MountPath: "/managed-addition-test", Driver: "AliyunDriveOpen", Addition: `{"token":"old"}`, Remark: "keep"}
	if err = db.CreateStorage(&s); err != nil {
		t.Fatal(err)
	}
	d := &managedAdditionStorage{}
	d.onInit = func() error {
		_, err := op.SaveDriverStorageAddition(s.ID, s.Addition, map[string]string{"token": "rotated"})
		return err
	}
	d.onDrop = func() error {
		current, err := db.GetStorageById(s.ID)
		if err != nil {
			return err
		}
		_, err = op.SaveDriverStorageAddition(s.ID, current.Addition, map[string]string{"token": "rotated-again"})
		return err
	}
	op.RegisterDriver(func() driver.Driver { return d })
	t.Cleanup(func() { _ = op.DeleteStorageById(context.Background(), s.ID) })
	if err = op.LoadStorage(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetStorageById(s.ID)
	if got.Addition != `{"token":"rotated"}` {
		t.Errorf("init overwrote rotated credentials: %s", got.Addition)
	}
	if err = op.DisableStorage(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetStorageById(s.ID)
	if got.Addition != `{"token":"rotated-again"}` || !got.Disabled || got.Remark != "keep" {
		t.Fatalf("disable overwrote storage: %+v", got)
	}
}

type rejectingUpdateStorage struct{ managedAdditionStorage }

func (*rejectingUpdateStorage) PrepareStorageUpdate(context.Context, string) (func(bool), error) {
	return nil, errors.New("stale credentials; reload configuration")
}
func TestStorageUpdateValidatesBeforeWriting(t *testing.T) {
	constructor, err := op.GetDriver("AliyunDriveOpen")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { op.RegisterDriver(constructor) })
	d := &rejectingUpdateStorage{}
	op.RegisterDriver(func() driver.Driver { return d })
	s := model.Storage{MountPath: "/update-addition-test", Driver: "AliyunDriveOpen", Addition: `{"token":"current"}`, Remark: "original"}
	if err = db.CreateStorage(&s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.DeleteStorageById(context.Background(), s.ID) })
	if err = op.LoadStorage(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	submitted := s
	submitted.Remark = "changed"
	submitted.Addition = `{"token":"stale"}`
	if err = op.UpdateStorage(context.Background(), submitted); err == nil {
		t.Error("stale update succeeded")
	}
	got, err := db.GetStorageById(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Addition != s.Addition || got.Remark != "original" {
		t.Fatalf("rejected update changed database: %+v", got)
	}
}

type preparedUpdateStorage struct {
	managedAdditionStorage
	outcomes []bool
}

func (d *preparedUpdateStorage) PrepareStorageUpdate(context.Context, string) (func(bool), error) {
	return func(committed bool) { d.outcomes = append(d.outcomes, committed) }, nil
}
func TestFailedStorageWriteRollsBackPreparation(t *testing.T) {
	constructor, err := op.GetDriver("AliyunDriveOpen")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { op.RegisterDriver(constructor) })
	d := &preparedUpdateStorage{}
	op.RegisterDriver(func() driver.Driver { return d })
	s := model.Storage{MountPath: "/prepared-update", Driver: "AliyunDriveOpen", Addition: `{"token":"current"}`}
	other := model.Storage{MountPath: "/prepared-conflict", Driver: "Local", Addition: `{}`}
	for _, row := range []*model.Storage{&s, &other} {
		if err = db.CreateStorage(row); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = op.DeleteStorageById(context.Background(), s.ID); _ = db.DeleteStorageById(other.ID) })
	if err = op.LoadStorage(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	submitted := s
	submitted.MountPath = other.MountPath
	if err = op.UpdateStorage(context.Background(), submitted); err == nil {
		t.Fatal("duplicate mount unexpectedly saved")
	}
	if len(d.outcomes) != 1 || d.outcomes[0] {
		t.Fatalf("failed save did not roll back preparation: %v", d.outcomes)
	}
	submitted = s
	submitted.Remark = "changed"
	if err = op.UpdateStorage(context.Background(), submitted); err != nil {
		t.Fatal(err)
	}
	if len(d.outcomes) != 2 || !d.outcomes[1] {
		t.Fatalf("successful save did not commit preparation: %v", d.outcomes)
	}
}

type serialLifecycleStorage struct {
	managedAdditionStorage
	prepares chan struct{}
}

func (d *serialLifecycleStorage) PrepareStorageUpdate(context.Context, string) (func(bool), error) {
	d.prepares <- struct{}{}
	return func(bool) {}, nil
}
func TestStorageUpdatesWaitForPriorInitialization(t *testing.T) {
	constructor, err := op.GetDriver("AliyunDriveOpen")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { op.RegisterDriver(constructor) })
	d := &serialLifecycleStorage{prepares: make(chan struct{}, 2)}
	started, release := make(chan struct{}), make(chan struct{})
	var initCount atomic.Int32
	d.onInit = func() error {
		if initCount.Add(1) == 2 {
			close(started)
			<-release
		}
		return nil
	}
	op.RegisterDriver(func() driver.Driver { return d })
	s := model.Storage{MountPath: "/serial-update", Driver: "AliyunDriveOpen", Addition: `{"token":"current"}`}
	if err = db.CreateStorage(&s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.DeleteStorageById(context.Background(), s.ID) })
	if err = op.LoadStorage(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- op.UpdateStorage(context.Background(), s) }()
	<-started
	<-d.prepares
	go func() { done <- op.UpdateStorage(context.Background(), s) }()
	select {
	case <-d.prepares:
		t.Error("second update entered before previous initialization completed")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	for i := 0; i < 2; i++ {
		if err = <-done; err != nil {
			t.Error(err)
		}
	}
}
