package deployer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func kinds(w *world) []string {
	var out []string
	for _, e := range w.state().Events {
		out = append(out, e.Kind)
	}
	return out
}

func TestSelfUpdateAfterDeployingADeployerChange(t *testing.T) {
	w := newWorld(t, stack())
	w.cfg.SelfUpdate = true
	started := 0
	w.d.StartSelfUpdate = func() error { started++; return nil }
	w.push("c2", "deployer change", stack(), "deploy/internal/x.go")
	require.NoError(t, w.d.Poll(ctx))
	assert.Equal(t, 1, started)
	assert.Contains(t, kinds(w), "deployer-updating")
	assert.NotContains(t, kinds(w), "deployer-outdated")
	assert.Equal(t, "deployed", w.state().LastResult)
}

func TestSelfUpdateForComposeFileChange(t *testing.T) {
	w := newWorld(t, stack())
	w.cfg.SelfUpdate = true
	started := 0
	w.d.StartSelfUpdate = func() error { started++; return nil }
	w.push("c2", "compose", stack(), "docker-compose.yaml")
	require.NoError(t, w.d.Poll(ctx))
	assert.Equal(t, 1, started)
}

func TestNoSelfUpdateForOtherChangesOrWhenOff(t *testing.T) {
	w := newWorld(t, stack())
	w.cfg.SelfUpdate = true
	started := 0
	w.d.StartSelfUpdate = func() error { started++; return nil }
	w.push("c2", "web", stack(), "web/a.go")
	require.NoError(t, w.d.Poll(ctx))
	assert.Zero(t, started, "the deployer didn't change")

	w.cfg.SelfUpdate = false
	w.push("c3", "deployer change", stack(), "deploy/internal/x.go")
	require.NoError(t, w.d.Poll(ctx))
	assert.Zero(t, started, "off: only says it's outdated")
	assert.Contains(t, kinds(w), "deployer-outdated")
}

func TestNoSelfUpdateWhenTheDeployFails(t *testing.T) {
	w := newWorld(t, stack())
	w.cfg.SelfUpdate = true
	started := 0
	w.d.StartSelfUpdate = func() error { started++; return nil }
	w.backupErr = errors.New("disk full")
	w.push("c2", "deployer change", stack(), "deploy/internal/x.go")
	_ = w.d.Poll(ctx)
	assert.Zero(t, started)
}

func TestSelfUpdateThatCantStart(t *testing.T) {
	w := newWorld(t, stack())
	w.cfg.SelfUpdate = true
	w.d.StartSelfUpdate = func() error { return errors.New("docker: no such service") }
	w.push("c2", "deployer change", stack(), "deploy/internal/x.go")
	require.NoError(t, w.d.Poll(ctx))
	s := w.state()
	assert.Equal(t, "deployer-update-failed", s.LastResult)
	assert.Equal(t, "deployer-update-failed", lastEvent(s).Kind)
}

func TestRecordSelfUpdate(t *testing.T) {
	w := newWorld(t, stack())
	file := filepath.Join(w.cfg.StateDir, "self-update.json")
	require.NoError(t, os.MkdirAll(w.cfg.StateDir, 0o755))
	require.NoError(t, os.WriteFile(file, []byte(`{"at":"2026-11-29T12:00:00Z","ok":true,"message":"running the new deployer"}`), 0o600))
	require.NoError(t, w.d.RecordSelfUpdate())
	assert.Equal(t, "deployer-updated", lastEvent(w.state()).Kind)
	assert.NoFileExists(t, file, "recorded once")
	require.NoError(t, w.d.RecordSelfUpdate(), "nothing to record")

	require.NoError(t, os.WriteFile(file, []byte(`{"at":"2026-11-29T12:00:00Z","ok":false,"message":"the new deployer didn't report within 5m; back on the previous one"}`), 0o600))
	require.NoError(t, w.d.RecordSelfUpdate())
	s := w.state()
	assert.Equal(t, "deployer-update-failed", s.LastResult)
	assert.Contains(t, lastEvent(s).Message, "back on the previous one")
}
