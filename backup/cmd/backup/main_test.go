package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
	"github.com/BatMichoo/homeserver/backup/internal/lock"
	"github.com/BatMichoo/homeserver/backup/internal/status"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCompose is a project with one volume to back up, or one whose config
// can't be read.
type fakeCompose struct{ err error }

func (f fakeCompose) Config(context.Context) (compose.Project, error) {
	p := compose.Project{Snapshots: []compose.Snapshot{{Name: "ca", Service: "certs", Path: "/ca"}}}
	return p, f.err
}
func (fakeCompose) Exec(context.Context, string, io.Reader, ...string) ([]byte, error) {
	return nil, nil
}
func (fakeCompose) IsRunning(context.Context, string) (bool, error) { return false, nil }
func (fakeCompose) Stop(context.Context, string) error              { return nil }
func (fakeCompose) Start(context.Context, string) error             { return nil }
func (fakeCompose) TarOut(context.Context, compose.Snapshot) ([]byte, error) {
	return []byte("archive"), nil
}
func (fakeCompose) TarIn(context.Context, compose.Snapshot, []byte) error { return nil }

// fakeGit answers `git rev-parse HEAD`.
type fakeGit struct{}

func (fakeGit) Run(context.Context, string, io.Reader, string, ...string) ([]byte, error) {
	return []byte("abc1234\n"), nil
}

func testDeps(t *testing.T, now time.Time) deps {
	root := t.TempDir()
	return deps{
		Compose:    fakeCompose{},
		R:          fakeGit{},
		ProjectDir: filepath.Join(root, "checkout"),
		BackupDir:  filepath.Join(root, "backups"),
		PublicDir:  filepath.Join(root, "public"),
		Keep:       14,
		LockWait:   time.Minute,
		Now:        func() time.Time { return now },
		Log:        log.New(io.Discard, "", 0),
	}
}

func TestRunOnceHoldsLock(t *testing.T) {
	d := testDeps(t, time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC))
	unlock, err := lock.Lock(filepath.Join(d.ProjectDir, ".deploy"), time.Second)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- runOnce(context.Background(), d) }()
	select {
	case err := <-done:
		t.Fatalf("runOnce finished while the lock was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_, err = os.Stat(filepath.Join(d.PublicDir, "backup.json"))
	assert.ErrorIs(t, err, fs.ErrNotExist, "no status before the lock is taken")

	unlock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("runOnce did not proceed after the lock was released")
	}
	s, err := status.Read(d.PublicDir)
	require.NoError(t, err)
	assert.Equal(t, "ok", s.Result)
	assert.Equal(t, 1, s.Kept)
	require.NotNil(t, s.LastSuccess)
	assert.Nil(t, s.NextRun)
	// The lock is free again.
	unlock, err = lock.Lock(filepath.Join(d.ProjectDir, ".deploy"), 0)
	require.NoError(t, err)
	unlock()
}

func TestRunOnceReportsFailure(t *testing.T) {
	good := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	d := testDeps(t, good)
	require.NoError(t, runOnce(context.Background(), d))
	first, err := status.Read(d.PublicDir)
	require.NoError(t, err)
	require.Positive(t, first.SizeBytes)

	bad := good.Add(24 * time.Hour)
	d.Now = func() time.Time { return bad }
	d.Compose = fakeCompose{err: errors.New("compose is broken")}
	err = runOnce(context.Background(), d)
	require.ErrorContains(t, err, "compose is broken")

	s, err := status.Read(d.PublicDir)
	require.NoError(t, err)
	assert.Equal(t, "failed", s.Result)
	assert.Contains(t, s.Error, "compose is broken")
	assert.True(t, bad.Equal(s.LastAttempt))
	require.NotNil(t, s.LastSuccess)
	assert.True(t, good.Equal(*s.LastSuccess), "last success kept from the previous good folder")
	assert.Equal(t, first.SizeBytes, s.SizeBytes)
	assert.Equal(t, 1, s.Kept)
}

func TestRunOnceWritesNextRun(t *testing.T) {
	now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	d := testDeps(t, now)
	next := now.Add(24 * time.Hour)
	d.Next = func(ok bool) time.Time {
		assert.True(t, ok)
		return next
	}
	require.NoError(t, runOnce(context.Background(), d))
	s, err := status.Read(d.PublicDir)
	require.NoError(t, err)
	require.NotNil(t, s.NextRun)
	assert.True(t, next.Equal(*s.NextRun))
}

func TestNextAfter(t *testing.T) {
	now := time.Date(2026, 12, 23, 3, 0, 5, 0, time.UTC)
	// After a success: the next 03:00.
	assert.Equal(t, time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC), nextAfter(now, 3, 0, true))
	// After a failure: an hour later, not every minute.
	assert.Equal(t, now.Add(time.Hour), nextAfter(now, 3, 0, false))
}

func TestStartStatus(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	d := testDeps(t, now)
	// Nothing yet: the service is on, the first backup comes soon.
	next := now.Add(time.Minute)
	require.NoError(t, writeStartStatus(d, next))
	s, err := status.Read(d.PublicDir)
	require.NoError(t, err)
	assert.Nil(t, s.LastSuccess)
	assert.True(t, next.Equal(*s.NextRun))

	// A failure on file is kept; only the next run changes.
	require.NoError(t, status.Write(d.PublicDir, status.Status{LastAttempt: now, Result: "failed", Error: "boom"}))
	next = now.Add(time.Hour)
	require.NoError(t, writeStartStatus(d, next))
	s, err = status.Read(d.PublicDir)
	require.NoError(t, err)
	assert.Equal(t, "failed", s.Result)
	assert.Equal(t, "boom", s.Error)
	assert.True(t, next.Equal(*s.NextRun))
}
