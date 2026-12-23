package snapshot

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fake struct {
	proj     compose.Project
	running  map[string]bool
	calls    []string
	tarErr   map[string]error
	tarOut   map[string][]byte // what TarOut returns instead of an archive
	dumpTail string
	// stopped, when set, is the stopped-services file; Stop records what it
	// holds at that moment in atStop.
	stopped string
	atStop  []string
}

func newFake() *fake {
	return &fake{
		proj: compose.Project{
			Postgres: []string{"db"},
			Snapshots: []compose.Snapshot{
				{Name: "ca", Service: "certs", Path: "/ca"},
				{Name: "jellyfin", Service: "jellyfin", Path: "/config", Stop: true},
			},
		},
		running:  map[string]bool{"db": true, "jellyfin": true},
		tarErr:   map[string]error{},
		tarOut:   map[string][]byte{},
		dumpTail: "-- PostgreSQL database dump complete\n",
	}
}

func (f *fake) Config(context.Context) (compose.Project, error) { return f.proj, nil }
func (f *fake) Exec(_ context.Context, svc string, _ io.Reader, cmd ...string) ([]byte, error) {
	switch cmd[0] {
	case "pg_dumpall":
		return []byte("CREATE ROLE app;\n"), nil
	case "psql":
		return []byte("app\nauth\n"), nil
	}
	return []byte("-- dump of " + cmd[len(cmd)-1] + "\n" + f.dumpTail), nil
}
func (f *fake) IsRunning(_ context.Context, svc string) (bool, error) { return f.running[svc], nil }
func (f *fake) Stop(_ context.Context, svc string) error {
	f.calls = append(f.calls, "Stop("+svc+")")
	if f.stopped != "" {
		b, _ := os.ReadFile(f.stopped)
		f.atStop = append(f.atStop, string(b))
	}
	return nil
}
func (f *fake) Start(ctx context.Context, svc string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, "Start("+svc+")")
	return nil
}
func (f *fake) TarOut(ctx context.Context, s compose.Snapshot) ([]byte, error) {
	f.calls = append(f.calls, "TarOut("+s.Service+")")
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.tarErr[s.Service]; err != nil {
		return nil, err
	}
	if b, ok := f.tarOut[s.Service]; ok {
		return b, nil
	}
	return testArchive(s.Name), nil
}
func (f *fake) TarIn(context.Context, compose.Snapshot, []byte) error { return nil }

// testArchive is a small tar.gz holding one file, named after name.
func testArchive(name string) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	body := []byte("data of " + name)
	_ = tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o600, Size: int64(len(body))})
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

// stoppedFile is a path for Take's stopped-services file.
func stoppedFile(t *testing.T) string { return filepath.Join(t.TempDir(), "backup-stopped") }

func clock(t time.Time) func() time.Time { return func() time.Time { return t } }

var t0 = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)

func TestTakeWritesCompleteFolder(t *testing.T) {
	dir := t.TempDir()
	res, err := Take(context.Background(), newFake(), dir, "abc1234", 14, clock(t0), stoppedFile(t))
	require.NoError(t, err)

	folder := filepath.Join(dir, "20261223-010000")
	assert.Equal(t, folder, res.Dir)
	info, err := os.Stat(folder)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	want := []string{
		"manifest.json",
		"postgres-db-app.sql.gz", "postgres-db-auth.sql.gz", "postgres-db-globals.sql.gz",
		"volume-ca.tar.gz", "volume-jellyfin.tar.gz",
	}
	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
		fi, err := e.Info()
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), e.Name())
	}
	assert.Equal(t, want, got)

	m, err := ReadManifest(filepath.Join(folder, "manifest.json"))
	require.NoError(t, err)
	assert.Equal(t, "abc1234", m.Commit)
	assert.Len(t, m.Files, 5)
	var size int64
	for _, f := range m.Files {
		b, err := os.ReadFile(filepath.Join(folder, f.Name))
		require.NoError(t, err)
		sum := sha256.Sum256(b)
		assert.Equal(t, hex.EncodeToString(sum[:]), f.SHA256, f.Name)
		assert.Equal(t, int64(len(b)), f.Size, f.Name)
		size += f.Size
	}
	assert.Equal(t, size, res.Size)
	assert.Equal(t, 1, res.Kept)
	assert.Equal(t, File{Name: "postgres-db-auth.sql.gz", Size: m.Files[2].Size, SHA256: m.Files[2].SHA256,
		Kind: "postgres", Service: "db", Database: "auth"}, m.Files[2])

	// The dump is gzip of the dump text.
	f, err := os.Open(filepath.Join(folder, "postgres-db-auth.sql.gz"))
	require.NoError(t, err)
	defer f.Close()
	zr, err := gzip.NewReader(f)
	require.NoError(t, err)
	text, _ := io.ReadAll(zr)
	assert.Contains(t, string(text), "dump complete")

	left, _ := filepath.Glob(filepath.Join(dir, "*.partial"))
	assert.Empty(t, left)
}

func TestTakeStopsAndRestarts(t *testing.T) {
	f := newFake()
	_, err := Take(context.Background(), f, t.TempDir(), "c", 14, clock(t0), stoppedFile(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"TarOut(certs)", "Stop(jellyfin)", "TarOut(jellyfin)", "Start(jellyfin)"}, f.calls)

	f = newFake()
	f.running["jellyfin"] = false
	_, err = Take(context.Background(), f, t.TempDir(), "c", 14, clock(t0), stoppedFile(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"TarOut(certs)", "TarOut(jellyfin)"}, f.calls)
}

// A service stopped for a copy is in the stopped file while it is down, so
// a crash during the copy can't leave it stopped for good. A normal backup
// leaves no file.
func TestTakeRecordsStoppedService(t *testing.T) {
	f := newFake()
	f.stopped = stoppedFile(t)
	_, err := Take(context.Background(), f, t.TempDir(), "c", 14, clock(t0), f.stopped)
	require.NoError(t, err)
	assert.Equal(t, []string{"jellyfin\n"}, f.atStop)
	assert.NoFileExists(t, f.stopped)
}

func TestTakeFailureKeepsOldAndRestartsServices(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "20261222-010000")
	require.NoError(t, os.Mkdir(old, 0o700))

	f := newFake()
	f.tarErr["jellyfin"] = errors.New("disk full")
	stopped := stoppedFile(t)
	_, err := Take(context.Background(), f, dir, "c", 14, clock(t0), stopped)
	require.ErrorContains(t, err, "disk full")
	assert.Contains(t, f.calls, "Start(jellyfin)")
	assert.NoFileExists(t, stopped, "started again, so no longer recorded")

	assert.DirExists(t, old)
	assert.DirExists(t, filepath.Join(dir, "20261223-010000.partial"))
	names, err := List(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"20261222-010000"}, names)
}

// A copy whose output isn't an archive (compose printing a build log, say)
// fails the backup instead of being saved, and the service is started again.
func TestTakeRejectsNonArchive(t *testing.T) {
	dir := t.TempDir()
	f := newFake()
	f.tarOut["jellyfin"] = []byte("Building jellyfin\n#1 [internal] load build definition\n")
	_, err := Take(context.Background(), f, dir, "c", 14, clock(t0), stoppedFile(t))
	require.ErrorContains(t, err, "volume jellyfin: not a tar.gz archive (is the jellyfin image missing? run make up first)")
	assert.Contains(t, f.calls, "Start(jellyfin)")
	names, err := List(dir)
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestTakeIncompleteDump(t *testing.T) {
	f := newFake()
	f.dumpTail = "-- cut off\n"
	_, err := Take(context.Background(), f, t.TempDir(), "c", 14, clock(t0), stoppedFile(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db/app")
	assert.Contains(t, err.Error(), "incomplete")
}

func TestTakeRemovesOldPartial(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "x.partial")
	require.NoError(t, os.MkdirAll(filepath.Join(stale, "sub"), 0o700))
	_, err := Take(context.Background(), newFake(), dir, "c", 14, clock(t0), stoppedFile(t))
	require.NoError(t, err)
	assert.NoDirExists(t, stale)
}

func TestTakePrunes(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 15; i++ {
		require.NoError(t, os.Mkdir(filepath.Join(dir, fmt.Sprintf("202612%02d-010000", i)), 0o700))
	}
	deployer := filepath.Join(dir, "db-auth-20261201-010000-abc1234.sql.gz")
	require.NoError(t, os.WriteFile(deployer, []byte("x"), 0o600))

	res, err := Take(context.Background(), newFake(), dir, "c", 14, clock(t0), stoppedFile(t))
	require.NoError(t, err)
	assert.Equal(t, 14, res.Kept)
	names, err := List(dir)
	require.NoError(t, err)
	require.Len(t, names, 14)
	assert.Equal(t, "20261203-010000", names[0])
	assert.Equal(t, "20261223-010000", names[13])
	assert.FileExists(t, deployer)
	assert.False(t, strings.Contains(strings.Join(names, ","), "20261201"))
}

func TestTakePostgresNotRunning(t *testing.T) {
	dir := t.TempDir()
	f := newFake()
	f.running["db"] = false
	_, err := Take(context.Background(), f, dir, "c", 14, clock(t0), stoppedFile(t))
	require.ErrorContains(t, err, "postgres service db is not running")
	names, err := List(dir)
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestTakeRestartsAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFake()
	f.proj.Postgres = nil
	f.proj.Snapshots = f.proj.Snapshots[1:] // jellyfin only
	_, err := Take(ctx, f, t.TempDir(), "c", 14, clock(t0), stoppedFile(t))
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, f.calls, "Start(jellyfin)")
}

// Services a crashed backup left stopped are started again and dropped
// from the file.
func TestStartStopped(t *testing.T) {
	path := stoppedFile(t)
	require.NoError(t, os.WriteFile(path, []byte("jellyfin\ntransmission\n"), 0o600))
	f := newFake()
	started, err := StartStopped(context.Background(), f, path)
	require.NoError(t, err)
	assert.Equal(t, []string{"jellyfin", "transmission"}, started)
	assert.Equal(t, []string{"Start(jellyfin)", "Start(transmission)"}, f.calls)
	assert.NoFileExists(t, path)

	// No file: nothing to do.
	f = newFake()
	started, err = StartStopped(context.Background(), f, path)
	require.NoError(t, err)
	assert.Empty(t, started)
	assert.Empty(t, f.calls)
}

// A service that doesn't start stays in the file for the next start.
func TestStartStoppedKeepsFailed(t *testing.T) {
	path := stoppedFile(t)
	require.NoError(t, os.WriteFile(path, []byte("jellyfin\n"), 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the fake's Start fails on a cancelled context
	_, err := StartStopped(ctx, newFake(), path)
	require.ErrorContains(t, err, "start jellyfin")
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "jellyfin\n", string(b))
}
