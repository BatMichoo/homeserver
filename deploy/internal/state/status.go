package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const statusEvents = 20

// status is public/status.json: what the dashboard (and a future
// notification service) reads. Version 1; nothing secret in it.
type status struct {
	Version  int `json:"version"`
	Deployed struct {
		Commit  string    `json:"commit"`
		Subject string    `json:"subject"`
		At      time.Time `json:"at"`
	} `json:"deployed"`
	LastResult string           `json:"last_result"`
	Held       []statusHeld     `json:"held"`
	CertExpiry *time.Time       `json:"cert_expiry"`
	BootedAt   *time.Time       `json:"booted_at,omitempty"`
	Deploying  *statusDeploying `json:"deploying"`
	Waiting    *statusWaiting   `json:"waiting"`
	Events     []statusEvent    `json:"events"`
	UpdatedAt  time.Time        `json:"updated_at"`
}

type statusDeploying struct {
	Commit  string    `json:"commit"`
	Subject string    `json:"subject"`
	Since   time.Time `json:"since"`
	Step    string    `json:"step"`
	Service string    `json:"service,omitempty"`
}

type statusWaiting struct {
	Commit string    `json:"commit"`
	Since  time.Time `json:"since"`
	Reason string    `json:"reason"`
}

type statusHeld struct {
	Service string    `json:"service"`
	Commit  string    `json:"commit"`
	Since   time.Time `json:"since"`
	Reason  string    `json:"reason"`
}

type statusEvent struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Commit  string    `json:"commit,omitempty"`
	Service string    `json:"service,omitempty"`
	Message string    `json:"message"`
}

// WriteStatus writes dir/public/status.json from s, as of now.
func WriteStatus(dir string, s *State, now time.Time) error {
	st := status{Version: 1, LastResult: s.LastResult, Held: []statusHeld{}, Events: []statusEvent{}, UpdatedAt: now.UTC()}
	st.Deployed.Commit, st.Deployed.Subject, st.Deployed.At = s.Deployed.Commit, s.Deployed.Subject, s.Deployed.At
	if !s.CertExpiry.IsZero() {
		e := s.CertExpiry
		st.CertExpiry = &e
	}
	if p := s.Progress; p != nil {
		st.Deploying = &statusDeploying{Commit: p.Commit, Subject: p.Subject, Since: p.Since, Step: p.Step, Service: p.Service}
	}
	if w := s.Waiting; w != nil {
		st.Waiting = &statusWaiting{Commit: w.Commit, Since: w.Since, Reason: "ci"}
	}
	if b, ok := bootedAt(now); ok {
		st.BootedAt = &b
	}
	var names []string
	for n := range s.Held {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		h := s.Held[n]
		st.Held = append(st.Held, statusHeld{Service: n, Commit: h.Commit, Since: h.Since, Reason: h.Reason})
	}
	events := s.Events
	if len(events) > statusEvents {
		events = events[len(events)-statusEvents:]
	}
	for _, e := range events {
		st.Events = append(st.Events, statusEvent(e))
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "public", "status.json"), b, 0o644)
}

// uptimeFile is the kernel's uptime in seconds (first field). It is the
// host's even inside a container, so the dashboard can show when the
// server started and how long it has been up.
var uptimeFile = "/proc/uptime"

// bootedAt is when the server started, to the second; false when unknown.
func bootedAt(now time.Time) (time.Time, bool) {
	b, err := os.ReadFile(uptimeFile)
	if err != nil {
		return time.Time{}, false
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return time.Time{}, false
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || secs < 0 {
		return time.Time{}, false
	}
	return now.UTC().Add(-time.Duration(secs * float64(time.Second))).Truncate(time.Second), true
}
