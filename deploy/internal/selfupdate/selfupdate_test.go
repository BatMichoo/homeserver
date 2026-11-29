package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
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

// fakeDocker plays Docker for one swap: the deployer container runs
// image "old" until `up` recreates it on "new" (or "broken").
type fakeDocker struct {
	stateDir  string
	now       *time.Time
	newImage  string // what a build produces
	healthy   bool   // the new deployer reports in (writes status.json)
	buildErr  error
	running   string // image the deployer container runs
	calls     []string
	statusSet bool
}

func (f *fakeDocker) Run(_ context.Context, _ string, _ io.Reader, name string, args ...string) ([]byte, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, cmd)
	switch {
	case strings.Contains(cmd, " ps -q deployer"):
		return []byte("cid-" + f.running + "\n"), nil
	case strings.HasPrefix(cmd, "docker inspect --format {{.Image}}\t{{.Config.Image}}"):
		return []byte(f.running + "\thomeserver-deployer\n"), nil
	case strings.HasPrefix(cmd, "docker inspect --format {{.Image}}\t{{.State.Status}}"):
		return []byte(f.running + "\trunning\n"), nil
	case strings.Contains(cmd, " build deployer"):
		return nil, f.buildErr
	case strings.HasPrefix(cmd, "docker image tag homeserver-deployer:previous"):
		f.running = "old-pending" // the tag is back; up recreates on it
		return nil, nil
	case strings.Contains(cmd, " up -d --no-deps --no-build"):
		if f.running == "old-pending" {
			f.running = "old"
			return nil, nil
		}
		f.running = f.newImage
		if f.healthy {
			// The new deployer writes status.json as it starts.
			ts := f.now.Add(10 * time.Second).UTC().Format(time.RFC3339)
			_ = os.WriteFile(filepath.Join(f.stateDir, "public", "status.json"), []byte(`{"updated_at":"`+ts+`"}`), 0o644)
		}
		return nil, nil
	}
	return nil, nil
}

func updater(t *testing.T, f *fakeDocker) (*Updater, *time.Time) {
	dir := t.TempDir()
	state := filepath.Join(dir, ".deploy")
	require.NoError(t, os.MkdirAll(filepath.Join(state, "public"), 0o755))
	now := t0
	f.stateDir, f.now, f.running = state, &now, "old"
	locked := false
	u := &Updater{
		R: f, Dir: dir, StateDir: state,
		Lock:  func() (func(), error) { locked = true; return func() { locked = false }, nil },
		Now:   func() time.Time { return now },
		Sleep: func(d time.Duration) { now = now.Add(d) },
		Wait:  5 * time.Minute, Every: 5 * time.Second,
	}
	_ = locked
	return u, &now
}

func result(t *testing.T, u *Updater) Result {
	b, err := os.ReadFile(filepath.Join(u.StateDir, "self-update.json"))
	require.NoError(t, err)
	var r Result
	require.NoError(t, json.Unmarshal(b, &r))
	return r
}

func TestUpdateGood(t *testing.T) {
	f := &fakeDocker{newImage: "new", healthy: true}
	u, _ := updater(t, f)
	require.NoError(t, u.Run(context.Background()))
	assert.Equal(t, "new", f.running)
	r := result(t, u)
	assert.True(t, r.OK, r.Message)
	assert.Contains(t, strings.Join(f.calls, "\n"), "docker image tag old homeserver-deployer:previous", "the old one kept for going back")
	assert.NotContains(t, strings.Join(f.calls, "\n"), "--force-recreate")
}

func TestUpdateBadGoesBack(t *testing.T) {
	f := &fakeDocker{newImage: "broken", healthy: false}
	u, _ := updater(t, f)
	assert.Error(t, u.Run(context.Background()))
	assert.Equal(t, "old", f.running, "back on the previous deployer")
	r := result(t, u)
	assert.False(t, r.OK)
	assert.Contains(t, r.Message, "previous")
	calls := strings.Join(f.calls, "\n")
	assert.Contains(t, calls, "docker image tag homeserver-deployer:previous homeserver-deployer")
	assert.Contains(t, calls, "--force-recreate")
}

func TestUpdateBuildFailsChangesNothing(t *testing.T) {
	f := &fakeDocker{newImage: "new", buildErr: errors.New("no space left")}
	u, _ := updater(t, f)
	assert.Error(t, u.Run(context.Background()))
	assert.Equal(t, "old", f.running)
	assert.NotContains(t, strings.Join(f.calls, "\n"), " up ")
	r := result(t, u)
	assert.False(t, r.OK)
	assert.Contains(t, r.Message, "no space left")
}
