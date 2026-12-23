package compose

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/project.json")
	require.NoError(t, err)
	p, err := Parse(b)
	require.NoError(t, err)

	assert.Equal(t, []string{"db"}, p.Postgres)
	assert.Equal(t, []Snapshot{
		{Name: "ca", Service: "certs", Path: "/ca"},
		{Name: "jellyfin", Service: "jellyfin", Path: "/config", Stop: true, Exclude: []string{"metadata", "log"}},
		{Name: "transmission", Service: "transmission", Path: "/config", Stop: true},
		{Name: "tv-key", Service: "android", Path: "/data"},
	}, p.Snapshots)
	assert.ElementsMatch(t, []string{"auth", "media", "expenser", "jellyfin", "transmission", "android"}, p.Running)
	for _, n := range []string{"nginx", "db", "deployer", "backup", "certs", "db-setup"} {
		assert.NotContains(t, p.Running, n)
	}
}

func TestParseBadSnapshotLabel(t *testing.T) {
	one := func(label string) string {
		return `{"services":{"a":{"labels":{"homeserver.snapshot":"` + label + `"}}}}`
	}
	for _, label := range []string{"nopath", ":/x", "x:"} {
		_, err := Parse([]byte(one(label)))
		assert.Error(t, err, label)
	}
	_, err := Parse([]byte(`{"services":{
		"a":{"labels":{"homeserver.snapshot":"same:/a"}},
		"b":{"labels":{"homeserver.snapshot":"same:/b"}}}}`))
	assert.Error(t, err)
}

type call struct {
	name  string
	args  []string
	stdin []byte
}

type fakeRunner struct{ calls []call }

func (f *fakeRunner) Run(_ context.Context, _ string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	c := call{name: name, args: args}
	if stdin != nil {
		c.stdin, _ = io.ReadAll(stdin)
	}
	f.calls = append(f.calls, c)
	return nil, nil
}

func prefix(dir string, override bool) []string {
	a := []string{"compose", "--project-directory", dir, "-f", filepath.Join(dir, "docker-compose.yaml")}
	if override {
		a = append(a, "-f", filepath.Join(dir, ".deploy", "override.yaml"))
	}
	return a
}

func TestTarOutArgs(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{}
	c := Client{R: f, Dir: dir}
	s := Snapshot{Name: "jellyfin", Service: "jellyfin", Path: "/config", Exclude: []string{"metadata", "log"}}
	_, err := c.TarOut(context.Background(), s)
	require.NoError(t, err)
	require.Len(t, f.calls, 1)
	assert.Equal(t, "docker", f.calls[0].name)
	assert.Equal(t, append(prefix(dir, false), "run", "--rm", "--no-deps", "-T", "--user", "0", "--entrypoint", "tar",
		"jellyfin", "czf", "-", "--numeric-owner", "-C", "/config", "--exclude=./metadata", "--exclude=./log", "."),
		f.calls[0].args)

	// With an override file, it is passed too.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".deploy"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".deploy", "override.yaml"), nil, 0o644))
	_, err = c.TarOut(context.Background(), Snapshot{Service: "certs", Path: "/ca"})
	require.NoError(t, err)
	assert.Equal(t, append(prefix(dir, true), "run", "--rm", "--no-deps", "-T", "--user", "0", "--entrypoint", "tar",
		"certs", "czf", "-", "--numeric-owner", "-C", "/ca", "."), f.calls[1].args)
}

func TestTarInArgs(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{}
	c := Client{R: f, Dir: dir}
	s := Snapshot{Service: "jellyfin", Path: "/config", Exclude: []string{"metadata", "log"}}
	require.NoError(t, c.TarIn(context.Background(), s, []byte("archive")))
	require.Len(t, f.calls, 1)
	want := append(prefix(dir, false), "run", "--rm", "--no-deps", "-T", "--user", "0", "--entrypoint", "sh",
		"jellyfin", "-c", tarInScript, "sh", "/config", "metadata", "log")
	assert.Equal(t, want, f.calls[0].args)
	assert.Equal(t, []byte("archive"), f.calls[0].stdin)
}

// The script really replaces the folder and keeps the excluded entries.
func TestTarInScriptReplacesFolder(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "new.txt"), []byte("new"), 0o644))
	var archive bytes.Buffer
	tar := exec.Command("tar", "czf", "-", "-C", src, ".")
	tar.Stdout = &archive
	require.NoError(t, tar.Run())

	dst := t.TempDir()
	for _, n := range []string{"old.txt", ".hidden", "metadata", "log"} {
		require.NoError(t, os.WriteFile(filepath.Join(dst, n), []byte("old"), 0o644))
	}
	cmd := exec.Command("sh", "-c", tarInScript, "sh", dst, "metadata", "log")
	cmd.Stdin = &archive
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	entries, err := os.ReadDir(dst)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"new.txt", "metadata", "log"}, names)
}
