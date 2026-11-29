package deployer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/BatMichoo/homeserver/deploy/internal/ci"
	"github.com/BatMichoo/homeserver/deploy/internal/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publicStatus is what the dashboard reads of status.json about updates.
type publicStatus struct {
	Deploying *struct {
		Commit, Subject, Step, Service string
	} `json:"deploying"`
	Waiting *struct {
		Commit, Reason string
	} `json:"waiting"`
}

func (w *world) status() publicStatus {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(w.cfg.StateDir, "public", "status.json"))
	require.NoError(w.t, err)
	var s publicStatus
	require.NoError(w.t, json.Unmarshal(b, &s))
	return s
}

func TestPollShowsItsProgress(t *testing.T) {
	w := newWorld(t, stack())
	w.push("c2", "new web", stack(), "web/a.go")
	var during publicStatus
	w.compose.onUp = func(string) { during = w.status() }
	require.NoError(t, w.d.Poll(ctx))
	require.NotNil(t, during.Deploying, "status.json says an update is running")
	assert.Equal(t, "c2", during.Deploying.Commit)
	assert.Equal(t, "new web", during.Deploying.Subject)
	assert.Equal(t, "start", during.Deploying.Step)
	assert.Equal(t, "web", during.Deploying.Service)
	assert.Nil(t, w.status().Deploying, "and nothing once it's done")
}

func TestPollProgressClearedWhenItFails(t *testing.T) {
	w := newWorld(t, stack())
	w.push("c2", "new web", stack(), "web/a.go")
	w.compose.buildFails["web"] = true
	_ = w.d.Poll(ctx)
	assert.Nil(t, w.status().Deploying)
}

func TestPollSaysItWaitsForCI(t *testing.T) {
	w := newWorld(t, stack())
	w.push("c2", "x", stack(), "web/a.go")
	w.ci["c2"] = ci.Pending
	require.NoError(t, w.d.Poll(ctx))
	s := w.status()
	require.NotNil(t, s.Waiting)
	assert.Equal(t, "c2", s.Waiting.Commit)
	assert.Equal(t, "ci", s.Waiting.Reason)

	w.ci["c2"] = ci.Success
	require.NoError(t, w.d.Poll(ctx))
	assert.Nil(t, w.status().Waiting, "deployed: no longer waiting")
}

func TestPollStopsWaitingWhenCIFails(t *testing.T) {
	w := newWorld(t, stack())
	w.push("c2", "x", stack(), "web/a.go")
	w.ci["c2"] = ci.Pending
	require.NoError(t, w.d.Poll(ctx))
	w.ci["c2"] = ci.Failure
	require.NoError(t, w.d.Poll(ctx))
	assert.Nil(t, w.status().Waiting)
}

// The step is for the dashboard only: writing it must not save the
// deploy's half-done state (held services already edited in memory),
// which a crash recovery would then take for the state before the deploy.
func TestPollStepDoesNotSaveHalfDoneState(t *testing.T) {
	w := newWorld(t, stack())
	w.d.st.Held["web"] = state.Held{Service: "web", Commit: "c1", Reason: "held before this deploy"}
	require.NoError(t, w.d.save())
	w.push("c2", "new web", stack(), "web/a.go") // changing web drops its hold, in memory first
	var onDisk *state.State
	w.compose.onUp = func(string) { onDisk = w.state() }
	require.NoError(t, w.d.Poll(ctx))
	require.NotNil(t, onDisk)
	assert.Contains(t, onDisk.Held, "web", "state.json still has the holds from before the deploy while it runs")
}

func TestBlockedStopsWaiting(t *testing.T) {
	w := newWorld(t, stack())
	w.push("c2", "x", stack(), "web/a.go")
	w.ci["c2"] = ci.Pending
	require.NoError(t, w.d.Poll(ctx))
	require.NotNil(t, w.status().Waiting)
	require.NoError(t, w.d.blocked("checkout has diverged from the remote branch"))
	assert.Nil(t, w.status().Waiting)
}

func TestWaitingForCI(t *testing.T) {
	w := newWorld(t, stack())
	assert.False(t, w.d.WaitingForCI())
	w.push("c2", "x", stack(), "web/a.go")
	w.ci["c2"] = ci.Pending
	require.NoError(t, w.d.Poll(ctx))
	assert.True(t, w.d.WaitingForCI())
}
