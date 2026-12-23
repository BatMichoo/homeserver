package snapshot

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restoreFake records what a restore does, with what each psql got on stdin.
type restoreFake struct {
	proj    compose.Project
	running map[string]bool
	calls   []string
	stdin   []string // one per Exec
	tarIn   map[string]string
}

func newRestoreFake() *restoreFake {
	return &restoreFake{
		proj: compose.Project{
			Postgres: []string{"db"},
			Snapshots: []compose.Snapshot{
				{Name: "ca", Service: "certs", Path: "/ca"},
				{Name: "jellyfin", Service: "jellyfin", Path: "/config", Stop: true, Exclude: []string{"metadata", "log"}},
			},
			Running: []string{"auth", "jellyfin", "web"},
		},
		running: map[string]bool{"db": true, "auth": true, "jellyfin": true, "web": false, "certs": false},
		tarIn:   map[string]string{},
	}
}

func (f *restoreFake) Config(context.Context) (compose.Project, error) { return f.proj, nil }
func (f *restoreFake) Exec(_ context.Context, svc string, stdin io.Reader, cmd ...string) ([]byte, error) {
	call := "Exec(" + svc
	for _, a := range cmd {
		call += " " + a
	}
	f.calls = append(f.calls, call+")")
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	f.stdin = append(f.stdin, string(in))
	return nil, nil
}
func (f *restoreFake) IsRunning(_ context.Context, svc string) (bool, error) {
	return f.running[svc], nil
}
func (f *restoreFake) Stop(_ context.Context, svc string) error {
	f.calls = append(f.calls, "Stop("+svc+")")
	return nil
}
func (f *restoreFake) Start(_ context.Context, svc string) error {
	f.calls = append(f.calls, "Start("+svc+")")
	return nil
}
func (f *restoreFake) TarOut(context.Context, compose.Snapshot) ([]byte, error) {
	return nil, nil
}
func (f *restoreFake) TarIn(_ context.Context, s compose.Snapshot, archive []byte) error {
	f.calls = append(f.calls, "TarIn("+s.Name+")")
	f.tarIn[s.Name] = string(archive)
	return nil
}

const globalsSQL = "CREATE ROLE app;\nCREATE ROLE postgres;\nALTER ROLE postgres WITH SUPERUSER INHERIT CREATEROLE CREATEDB LOGIN REPLICATION BYPASSRLS;\nALTER ROLE app WITH NOSUPERUSER LOGIN;\n"

// writeBackup makes a complete backup folder the way Take does.
func writeBackup(t *testing.T) string {
	t.Helper()
	return writeBackupWith(t, testArchive("ca"))
}

// writeBackupWith is writeBackup with ca as the bytes of volume-ca.tar.gz.
func writeBackupWith(t *testing.T, ca []byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "20261223-010000")
	require.NoError(t, os.Mkdir(dir, 0o700))
	w := &writer{dir: dir}
	require.NoError(t, w.addGzip(File{Name: "postgres-db-globals.sql.gz", Kind: "postgres-globals", Service: "db"}, []byte(globalsSQL)))
	require.NoError(t, w.addGzip(File{Name: "postgres-db-app.sql.gz", Kind: "postgres", Service: "db", Database: "app"}, []byte("-- app dump\n")))
	require.NoError(t, w.addGzip(File{Name: "postgres-db-auth.sql.gz", Kind: "postgres", Service: "db", Database: "auth"}, []byte("-- auth dump\n")))
	_, err := w.addFile(File{Name: "volume-ca.tar.gz", Kind: "volume", Service: "certs", Snapshot: "ca"}, ca)
	require.NoError(t, err)
	_, err = w.addFile(File{Name: "volume-jellyfin.tar.gz", Kind: "volume", Service: "jellyfin", Snapshot: "jellyfin"}, testArchive("jellyfin"))
	require.NoError(t, err)
	b, err := json.Marshal(Manifest{Created: t0, Files: w.files})
	require.NoError(t, err)
	_, err = w.write(manifestName, b)
	require.NoError(t, err)
	return dir
}

const (
	psqlGlobals = "Exec(db psql -U postgres -d postgres -v VERBOSITY=terse)"
	psqlDump    = "Exec(db psql -U postgres -d postgres -v VERBOSITY=terse -v ON_ERROR_STOP=1)"
)

func TestVerifyAcceptsBackup(t *testing.T) {
	m, err := Verify(writeBackup(t))
	require.NoError(t, err)
	assert.Equal(t, t0, m.Created.UTC())
	assert.Len(t, m.Files, 5)
}

func TestVerifyRejectsTamperedFile(t *testing.T) {
	dir := writeBackup(t)
	path := filepath.Join(dir, "volume-jellyfin.tar.gz")
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	b[0] ^= 1 // same size, other bytes
	require.NoError(t, os.WriteFile(path, b, 0o600))

	_, err = Verify(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "volume-jellyfin.tar.gz")

	f := newRestoreFake()
	require.Error(t, Restore(context.Background(), f, dir, ""))
	assert.Empty(t, f.calls, "nothing stopped or loaded")
}

func TestVerifyRejectsMissingFile(t *testing.T) {
	dir := writeBackup(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "postgres-db-auth.sql.gz")))
	_, err := Verify(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "postgres-db-auth.sql.gz")

	// No manifest is no backup.
	require.NoError(t, os.Remove(filepath.Join(dir, manifestName)))
	_, err = Verify(dir)
	assert.Error(t, err)
}

func TestVerifyRejectsSizeMismatch(t *testing.T) {
	dir := writeBackup(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "volume-ca.tar.gz"), []byte("tar:ca and more"), 0o600))
	_, err := Verify(dir)
	assert.ErrorContains(t, err, "volume-ca.tar.gz")
}

func TestRestoreAllOrder(t *testing.T) {
	f := newRestoreFake()
	require.NoError(t, Restore(context.Background(), f, writeBackup(t), ""))
	// web isn't running and certs isn't either: neither is stopped. Nothing
	// is started again.
	assert.Equal(t, []string{
		"Stop(auth)", "Stop(jellyfin)",
		psqlGlobals, psqlDump, psqlDump,
		"TarIn(ca)", "TarIn(jellyfin)",
	}, f.calls)
	// The dumps go in ungzipped, in manifest order; the archives as they are.
	assert.Equal(t, "-- app dump\n", f.stdin[1])
	assert.Equal(t, "-- auth dump\n", f.stdin[2])
	assert.Equal(t, map[string]string{"ca": string(testArchive("ca")), "jellyfin": string(testArchive("jellyfin"))}, f.tarIn)
}

// A volume file that matches the manifest but isn't an archive stops the
// restore before anything is stopped or loaded.
func TestRestoreRejectsNonArchive(t *testing.T) {
	f := newRestoreFake()
	err := Restore(context.Background(), f, writeBackupWith(t, []byte("Building certs\n")), "")
	require.ErrorContains(t, err, "volume-ca.tar.gz: not a tar.gz archive")
	assert.Empty(t, f.calls)
}

func TestRestoreGlobalsSkipsPostgresRole(t *testing.T) {
	f := newRestoreFake()
	require.NoError(t, Restore(context.Background(), f, writeBackup(t), "db"))
	assert.Equal(t, "CREATE ROLE app;\nALTER ROLE app WITH NOSUPERUSER LOGIN;\n", f.stdin[0])
	assert.Equal(t, []string{"Stop(auth)", "Stop(jellyfin)", psqlGlobals, psqlDump, psqlDump}, f.calls)
}

func TestRestoreDBNeedsRunningPostgres(t *testing.T) {
	f := newRestoreFake()
	f.running["db"] = false
	err := Restore(context.Background(), f, writeBackup(t), "")
	assert.ErrorContains(t, err, "db is not running")
	assert.Empty(t, f.calls, "nothing stopped")
}

func TestRestorePartJellyfinOnly(t *testing.T) {
	f := newRestoreFake()
	f.running["db"] = false // not needed for a volume
	require.NoError(t, Restore(context.Background(), f, writeBackup(t), "jellyfin"))
	assert.Equal(t, []string{"Stop(jellyfin)", "TarIn(jellyfin)"}, f.calls)
}

func TestRestorePartStopsOwnerOutsideRunning(t *testing.T) {
	f := newRestoreFake()
	f.running["certs"] = true
	require.NoError(t, Restore(context.Background(), f, writeBackup(t), "ca"))
	assert.Equal(t, []string{"Stop(certs)", "TarIn(ca)"}, f.calls)
}

func TestRestoreUnknownPart(t *testing.T) {
	f := newRestoreFake()
	err := Restore(context.Background(), f, writeBackup(t), "photos")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown part "photos"`)
	assert.Contains(t, err.Error(), "db, ca, jellyfin")
	assert.Empty(t, f.calls)
}

func TestRestorePartMissingFromBackup(t *testing.T) {
	f := newRestoreFake()
	f.proj.Snapshots = append(f.proj.Snapshots, compose.Snapshot{Name: "transmission", Service: "transmission", Path: "/config"})
	err := Restore(context.Background(), f, writeBackup(t), "transmission")
	assert.ErrorContains(t, err, "no transmission")
	assert.Empty(t, f.calls)
}

func TestCheckPart(t *testing.T) {
	f := newRestoreFake()
	f.proj.Snapshots = append(f.proj.Snapshots, compose.Snapshot{Name: "transmission", Service: "transmission", Path: "/config"})
	m, err := Verify(writeBackup(t))
	require.NoError(t, err)
	require.NoError(t, CheckPart(context.Background(), f, m, "ca"))
	require.NoError(t, CheckPart(context.Background(), f, m, PartDB))
	assert.ErrorContains(t, CheckPart(context.Background(), f, m, "photos"), `unknown part "photos"`)
	assert.ErrorContains(t, CheckPart(context.Background(), f, m, "transmission"), "no transmission")
	assert.Empty(t, f.calls)
}
