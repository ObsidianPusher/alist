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

type maintenanceGateKey struct{}
type maintenanceGate struct {
	entered chan struct{}
	resume  chan struct{}
}
type maintenanceDriver struct{ local.Local }

func (d *maintenanceDriver) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	if gate, ok := ctx.Value(maintenanceGateKey{}).(*maintenanceGate); ok {
		gate.entered <- struct{}{}
		select {
		case <-gate.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return d.Local.List(ctx, dir, args)
}

func maintenanceService(t *testing.T) *Service {
	t.Helper()
	svc := setupListService(t)
	original, err := op.GetStorageByMountPath(svc.config.DocsRoot)
	require.NoError(t, err)
	constructor, err := op.GetDriver("Local")
	require.NoError(t, err)
	op.RegisterDriver(func() driver.Driver { return &maintenanceDriver{} })
	mount := svc.config.DocsRoot + "-maintenance"
	_, err = op.CreateStorage(context.Background(), model.Storage{MountPath: mount, Driver: "Local", Addition: original.GetStorage().Addition})
	op.RegisterDriver(constructor)
	require.NoError(t, err)
	svc.config.DocsRoot = mount
	return svc
}

func awaitMaintenanceEntry(t *testing.T, gate *maintenanceGate) {
	t.Helper()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("maintenance did not enter storage")
	}
}

func TestMaintenanceCoalescesTriggersAndAllowsReads(t *testing.T) {
	svc := maintenanceService(t)
	gate := &maintenanceGate{entered: make(chan struct{}, 32), resume: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(gate.resume) }) }
	defer release()
	ctx := context.WithValue(context.Background(), maintenanceGateKey{}, gate)
	_, err := svc.RebuildAsync(ctx)
	require.NoError(t, err)
	awaitMaintenanceEntry(t, gate)
	for n := 0; n < 5; n++ {
		_, err = svc.RebuildAsync(ctx)
		require.NoError(t, err)
	}
	readDone := make(chan error, 1)
	go func() { _, err := svc.Read(context.Background(), "README.md", 0, 0); readDone <- err }()
	select {
	case err := <-readDone:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("background maintenance blocked reading")
	}
	release()
	require.Eventually(t, func() bool { return !svc.Status().Running }, 5*time.Second, time.Millisecond)
	// Each scan visits the root and its nested directories. Compare against a
	// single scan instead of depending on the fixture's directory count.
	firstCount := len(gate.entered) + 1 // awaitMaintenanceEntry consumed the first entry.
	_, err = svc.RebuildAsync(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return !svc.Status().Running }, 5*time.Second, time.Millisecond)
	require.Equal(t, 2*(len(gate.entered)+1-firstCount), firstCount, "five pending triggers must produce exactly one additional scan")
}

func TestMaintenanceCloseCancelsAndWaits(t *testing.T) {
	svc := maintenanceService(t)
	gate := &maintenanceGate{entered: make(chan struct{}, 32), resume: make(chan struct{})}
	defer close(gate.resume)
	_, err := svc.RebuildAsync(context.WithValue(context.Background(), maintenanceGateKey{}, gate))
	require.NoError(t, err)
	awaitMaintenanceEntry(t, gate)
	closed := make(chan error, 1)
	go func() { closed <- svc.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel maintenance")
	}
	require.False(t, svc.Status().Running, "Close must wait for maintenance before closing its index")
	_, err = svc.RebuildAsync(context.Background())
	require.Error(t, err, "closed services must not start background work")
}

func TestMaintenanceSerialAcrossServiceHandles(t *testing.T) {
	svc := maintenanceService(t)
	cfg := svc.config
	cfg.DocsRoot += "-other"
	original, err := op.GetStorageByMountPath(svc.config.DocsRoot)
	require.NoError(t, err)
	constructor, err := op.GetDriver("Local")
	require.NoError(t, err)
	op.RegisterDriver(func() driver.Driver { return &maintenanceDriver{} })
	_, err = op.CreateStorage(context.Background(), model.Storage{MountPath: cfg.DocsRoot, Driver: "Local", Addition: original.GetStorage().Addition})
	op.RegisterDriver(constructor)
	require.NoError(t, err)
	other, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, other.Close()) })
	first := &maintenanceGate{entered: make(chan struct{}, 32), resume: make(chan struct{})}
	second := &maintenanceGate{entered: make(chan struct{}, 32), resume: make(chan struct{})}
	defer close(first.resume)
	defer close(second.resume)
	_, err = svc.RebuildAsync(context.WithValue(context.Background(), maintenanceGateKey{}, first))
	require.NoError(t, err)
	awaitMaintenanceEntry(t, first)
	_, err = other.RebuildAsync(context.WithValue(context.Background(), maintenanceGateKey{}, second))
	require.NoError(t, err)
	select {
	case <-second.entered:
		t.Fatal("maintenance scans overlapped across handles")
	case <-time.After(100 * time.Millisecond):
	}
	closed := make(chan error, 1)
	go func() { closed <- other.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("closing a queued service waited for another service's storage scan")
	}
}
