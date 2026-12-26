package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRetiredRuntimeRejectsNewRequests(t *testing.T) {
	state := &runtimeState{maintenanceStop: make(chan struct{})}
	// Request acquisition must reject a handle loaded before retirement.
	state.retire()
	require.False(t, state.acquire())
	require.Zero(t, state.requests.Load())
}

func TestAcquiredRuntimeStaysOpenUntilRequestCompletes(t *testing.T) {
	state := &runtimeState{maintenanceStop: make(chan struct{})}
	require.True(t, state.acquire())
	state.retire()
	select {
	case <-state.maintenanceStop:
		t.Fatal("active request lost its runtime")
	default:
	}
	state.release()
	select {
	case <-state.maintenanceStop:
	default:
		t.Fatal("retired runtime not closed after final request")
	}
}
