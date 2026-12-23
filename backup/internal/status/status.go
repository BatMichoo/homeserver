// Package status writes backup.json, what the dashboard reads about the
// nightly backups. Nothing secret in it.
package status

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// FileName is the status file in the public folder.
const FileName = "backup.json"

// Status is the last backup attempt and the next one.
type Status struct {
	LastAttempt time.Time  `json:"last_attempt"`
	LastSuccess *time.Time `json:"last_success"`
	Result      string     `json:"result"` // "ok" | "failed"
	Error       string     `json:"error,omitempty"`
	SizeBytes   int64      `json:"size_bytes"` // size of the last success
	Kept        int        `json:"kept"`
	NextRun     *time.Time `json:"next_run"` // null for `backup now`
}

// Write replaces dir/backup.json with s, through a temp file, so a reader
// never sees half a file.
func Write(dir string, s Status) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+FileName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, FileName))
}

// Read reads dir/backup.json.
func Read(dir string) (Status, error) {
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return Status{}, err
	}
	var s Status
	err = json.Unmarshal(b, &s)
	return s, err
}
