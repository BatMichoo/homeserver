package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
	"github.com/BatMichoo/homeserver/backup/internal/lock"
	"github.com/BatMichoo/homeserver/backup/internal/status"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCompose is a project with one volume to back up, or one whose config
// can't be read. When calls is set, it records Exec, Stop and Start.
type fakeCompose struct {
	err   error
	calls *[]string
}

func (f fakeCompose) record(call string) {
	if f.calls != nil {
		*f.calls = append(*f.calls, call)
	}
}

func (f fakeCompose) Config(context.Context) (compose.Project, error) {
	p := compose.Project{Snapshots: []compose.Snapshot{{Name: "ca", Service: "certs", Path: "/ca"}}}
	return p, f.err
}
func (f fakeCompose) Exec(_ context.Context, svc string, _ io.Reader, _ ...string) ([]byte, error) {
	f.record("Exec(" + svc + ")")
	return nil, nil
}
func (fakeCompose) IsRunning(context.Context, string) (bool, error) { return false, nil }
func (f fakeCompose) Stop(_ context.Context, svc string) error {
	f.record("Stop(" + svc + ")")
	return nil
}
func (f fakeCompose) Start(_ context.Context, svc string) error {
	f.record("Start(" + svc + ")")
	return nil
}
func (fakeCompose) TarOut(context.Context, compose.Snapshot) ([]byte, error) {
	return testArchive(), nil
}

// testArchive is a small tar.gz holding one file.
func testArchive() []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	_ = tw.WriteHeader(&tar.Header{Name: "./ca.key", Mode: 0o600, Size: 3})
	_, _ = tw.Write([]byte("key"))
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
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
	unlock, err := lock.Lock(context.Background(), filepath.Join(d.ProjectDir, ".deploy"), time.Second)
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
	unlock, err = lock.Lock(context.Background(), filepath.Join(d.ProjectDir, ".deploy"), 0)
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

// twoBackups takes backups at 01:00 and 02:00 and returns their names.
func twoBackups(t *testing.T, d *deps) (string, string) {
	t.Helper()
	for _, h := range []int{1, 2} {
		at := time.Date(2026, 12, 23, h, 0, 0, 0, time.UTC)
		d.Now = func() time.Time { return at }
		require.NoError(t, runOnce(context.Background(), *d))
	}
	return "20261223-010000", "20261223-020000"
}

func TestRestoreVerifyOnly(t *testing.T) {
	d := testDeps(t, time.Time{})
	older, newer := twoBackups(t, &d)
	// --verify-only takes no lock.
	unlock, err := lock.Lock(context.Background(), filepath.Join(d.ProjectDir, ".deploy"), time.Second)
	require.NoError(t, err)
	defer unlock()

	var out strings.Builder
	require.NoError(t, restore(context.Background(), d, []string{"--verify-only"}, &out))
	assert.Equal(t, newer+" 2026-12-23T02:00:00Z\n", out.String(), "the newest by default")

	out.Reset()
	require.NoError(t, restore(context.Background(), d, []string{"--verify-only", older}, &out))
	assert.Equal(t, older+" 2026-12-23T01:00:00Z\n", out.String())

	require.NoError(t, os.WriteFile(filepath.Join(d.BackupDir, older, "volume-ca.tar.gz"), []byte("archivX"), 0o600))
	err = restore(context.Background(), d, []string{"--verify-only", older}, io.Discard)
	assert.ErrorContains(t, err, "volume-ca.tar.gz")
}

// A PART typo is caught by the check, before the question, not after.
func TestRestoreVerifyOnlyChecksPart(t *testing.T) {
	d := testDeps(t, time.Time{})
	_, newer := twoBackups(t, &d)
	var calls []string
	d.Compose = fakeCompose{calls: &calls}

	err := restore(context.Background(), d, []string{"--verify-only", "--part", "photos"}, io.Discard)
	assert.ErrorContains(t, err, `unknown part "photos"`)
	assert.Empty(t, calls, "nothing stopped or loaded")

	var out strings.Builder
	require.NoError(t, restore(context.Background(), d, []string{"--verify-only", "--part", "ca"}, &out))
	assert.Equal(t, newer+" 2026-12-23T02:00:00Z\n", out.String())
	assert.Empty(t, calls)
}

func TestRestoreNeedsBackup(t *testing.T) {
	d := testDeps(t, time.Time{})
	err := restore(context.Background(), d, nil, io.Discard)
	assert.ErrorContains(t, err, "no complete backup")

	twoBackups(t, &d)
	err = restore(context.Background(), d, []string{"--verify-only", "../20261223-010000"}, io.Discard)
	assert.ErrorContains(t, err, "no complete backup named")
	err = restore(context.Background(), d, []string{"a", "b"}, io.Discard)
	assert.ErrorContains(t, err, "at most one")
}

func TestRestoreHoldsLock(t *testing.T) {
	d := testDeps(t, time.Time{})
	twoBackups(t, &d)
	unlock, err := lock.Lock(context.Background(), filepath.Join(d.ProjectDir, ".deploy"), time.Second)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- restore(context.Background(), d, []string{"--part", "ca"}, io.Discard) }()
	select {
	case err := <-done:
		t.Fatalf("restore finished while the lock was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("restore did not proceed after the lock was released")
	}

	err = restore(context.Background(), d, []string{"--part", "photos"}, io.Discard)
	assert.ErrorContains(t, err, `unknown part "photos"`)
}

// A backup that died during a copy left a service stopped: the next start
// of `run` or `now` starts it and clears the file.
func TestStartStoppedAtStartup(t *testing.T) {
	d := testDeps(t, time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	var calls []string
	d.Compose = fakeCompose{calls: &calls}
	path := filepath.Join(d.ProjectDir, ".deploy", "backup-stopped")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("jellyfin\n"), 0o600))

	startStopped(context.Background(), d)
	assert.Equal(t, []string{"Start(jellyfin)"}, calls)
	assert.NoFileExists(t, path)

	// Nothing left: nothing started.
	calls = nil
	startStopped(context.Background(), d)
	assert.Empty(t, calls)
}
