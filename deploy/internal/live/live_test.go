package live

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// fakeDocker answers docker ps and docker inspect.
type fakeDocker struct {
	ids     string
	inspect string
	calls   []string
}

func (f *fakeDocker) Run(_ context.Context, _ string, _ io.Reader, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if args[0] == "ps" {
		return []byte(f.ids), nil
	}
	return []byte(f.inspect), nil
}

func proc(t *testing.T) string {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "meminfo"), []byte(
		"MemTotal:       16000000 kB\nMemFree:         1000000 kB\nMemAvailable:    6000000 kB\nBuffers: 1 kB\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "loadavg"), []byte("0.52 0.70 1.10 2/900 12345\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cpuinfo"), []byte("processor\t: 0\nmodel name\t: x\n\nprocessor\t: 1\n\nprocessor\t: 2\n\nprocessor\t: 3\n"), 0o644))
	return dir
}

func TestCollect(t *testing.T) {
	d := &fakeDocker{ids: "aaa\nbbb\nccc\n", inspect: strings.Join([]string{
		"media\trunning\thealthy\t0\t2026-11-28T08:00:00.123Z\t0",
		"jellyfin\trestarting\t\t5\t2026-11-29T11:59:00Z\t1",
		"certs\texited\t\t0\t2026-11-28T07:59:00Z\t0",
	}, "\n") + "\n"}
	disk := t.TempDir()
	l := Collect(context.Background(), Sources{
		Proc:    proc(t),
		Disks:   []Disk{{Name: "system", Path: disk}, {Name: "media", Path: disk}}, // same drive
		Docker:  d,
		Project: func(context.Context) (string, error) { return "homeserver", nil },
	}, t0)

	assert.Equal(t, 1, l.Version)
	assert.Equal(t, t0, l.UpdatedAt)
	require.NotNil(t, l.Memory)
	assert.Equal(t, uint64(16000000*1024), l.Memory.Total)
	assert.Equal(t, uint64(6000000*1024), l.Memory.Available)
	assert.Equal(t, []float64{0.52, 0.70, 1.10}, l.Load)
	assert.Equal(t, 4, l.CPUs)
	require.Len(t, l.Disks, 1, "one drive, listed once")
	assert.Equal(t, "system", l.Disks[0].Name)
	assert.NotZero(t, l.Disks[0].Total)
	require.Len(t, l.Containers, 3)
	assert.Equal(t, Container{Service: "media", State: "running", Health: "healthy", Restarts: 0,
		StartedAt: time.Date(2026, 11, 28, 8, 0, 0, 123000000, time.UTC), ExitCode: 0}, l.Containers[2], "sorted by service")
	assert.Equal(t, "certs", l.Containers[0].Service)
	assert.Equal(t, 5, l.Containers[1].Restarts)
	assert.Equal(t, "restarting", l.Containers[1].State)
	assert.Contains(t, d.calls[0], "label=com.docker.compose.project=homeserver")
}

func TestCollectLeavesOutWhatItCantRead(t *testing.T) {
	l := Collect(context.Background(), Sources{
		Proc:    t.TempDir(), // nothing there
		Disks:   []Disk{{Name: "media", Path: filepath.Join(t.TempDir(), "missing")}},
		Docker:  &fakeDocker{},
		Project: func(context.Context) (string, error) { return "", os.ErrNotExist },
	}, t0)
	assert.Nil(t, l.Memory)
	assert.Empty(t, l.Load)
	assert.Empty(t, l.Disks)
	assert.Nil(t, l.Containers)
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, Write(dir, Live{Version: 1, UpdatedAt: t0, CPUs: 2}))
	b, err := os.ReadFile(filepath.Join(dir, "public", "live.json"))
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	assert.Equal(t, 1.0, m["version"])
	assert.Equal(t, "2026-11-29T12:00:00Z", m["updated_at"])
	info, _ := os.Stat(filepath.Join(dir, "public", "live.json"))
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}
