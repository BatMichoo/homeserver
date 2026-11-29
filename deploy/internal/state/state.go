// Package state is what the deployer remembers between polls (.deploy/
// in the checkout): skipped commits, held services, recent events, and
// the files it derives from them (override.yaml, public/status.json).
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	maxEvents  = 50
	maxSkipped = 200
)

// Held is a service kept on its previous version after its new one
// failed.
type Held struct {
	Service    string
	Commit     string // the commit whose version failed
	Reason     string
	Since      time.Time
	Image      string          // image ID it's pinned to; "" when it was never deployed
	Definition json.RawMessage // its previous compose definition; nil when never deployed
}

// Event is something the deployer did, for the status and a future
// notification service.
type Event struct {
	Time    time.Time
	Kind    string
	Commit  string `json:",omitempty"`
	Service string `json:",omitempty"`
	Message string
}

// Deploying marks a deploy in progress, so one cut short can be resumed.
// RollingBack is set once undoing it has started.
type Deploying struct {
	From, To    string
	RollingBack bool `json:",omitempty"`
}

// State is .deploy/state.json.
type State struct {
	Version  int
	Deployed struct {
		Commit, Subject string
		At              time.Time
	}
	LastResult string
	Skipped    []string
	Held       map[string]Held
	Events     []Event // newest last
	CertExpiry time.Time
	LastRun    map[string]time.Time // scheduled one-shots
	Deploying  *Deploying
	// For the dashboard only (status.json): the update running now, and a
	// commit waiting for its CI. Never used to recover from a crash.
	// Progress isn't even saved: a deployer that restarts isn't updating.
	Progress *Progress `json:"-"` // never saved: gone when the deployer restarts
	Waiting  *Waiting  `json:",omitempty"`
}

// Progress is the update the deployer is running: which commit, since
// when, and its step (backup, build, start or rollback; for build and
// start, the service).
type Progress struct {
	Commit, Subject string
	Since           time.Time
	Step, Service   string
}

// Waiting is a commit newer than the one running, waiting for its CI.
type Waiting struct {
	Commit string
	Since  time.Time
}

// Load reads dir/state.json; a missing file is an empty state.
func Load(dir string) (*State, error) {
	s := &State{Version: 1}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}
	return s, nil
}

// Save writes dir/state.json atomically (a crash leaves the old file).
func (s *State) Save(dir string) error {
	s.Version = 1
	b, err := json.Marshal(s) // compact: indenting would reformat stored definitions
	if err != nil {
		return err
	}
	// Private: held definitions carry interpolated settings (passwords).
	return writeAtomic(filepath.Join(dir, "state.json"), b, 0o600)
}

// Add records an event, keeping the newest 50.
func (s *State) Add(e Event) {
	s.Events = append(s.Events, e)
	if len(s.Events) > maxEvents {
		s.Events = s.Events[len(s.Events)-maxEvents:]
	}
}

// Skip records a commit that must never be deployed (the newest 200 are
// kept; older ones are far behind the branch anyway).
func (s *State) Skip(sha string) {
	if s.IsSkipped(sha) {
		return
	}
	s.Skipped = append(s.Skipped, sha)
	if len(s.Skipped) > maxSkipped {
		s.Skipped = s.Skipped[len(s.Skipped)-maxSkipped:]
	}
}

// IsSkipped is true for a commit that must never be deployed.
func (s *State) IsSkipped(sha string) bool { return slices.Contains(s.Skipped, sha) }

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
