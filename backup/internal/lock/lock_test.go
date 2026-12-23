package lock

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLockWaitsAndTimesOut(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(context.Background(), dir, time.Second)
	require.NoError(t, err)

	_, err = Lock(context.Background(), dir, 100*time.Millisecond)
	assert.ErrorContains(t, err, "is locked")

	unlock()
	unlock, err = Lock(context.Background(), dir, 0)
	require.NoError(t, err)
	unlock()
}

// A SIGTERM while waiting for a deploy must not hang until the wait ends.
func TestLockReturnsWhenCancelled(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(context.Background(), dir, time.Second)
	require.NoError(t, err)
	defer unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Lock(ctx, dir, time.Hour)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("Lock did not return within 1 s of the cancel")
	}
}
