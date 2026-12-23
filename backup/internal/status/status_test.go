package status

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatusWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	next := at.Add(24 * time.Hour)
	s := Status{LastAttempt: at, LastSuccess: &at, Result: "ok", SizeBytes: 82, Kept: 3, NextRun: &next}
	require.NoError(t, Write(dir, s))
	// Overwriting replaces the file whole.
	s.Kept = 4
	require.NoError(t, Write(dir, s))

	path := filepath.Join(dir, "backup.json")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(b, &got))
	assert.Equal(t, "ok", got["result"])
	assert.Equal(t, float64(4), got["kept"])
	assert.NotContains(t, got, "error")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temp files left behind")

	back, err := Read(dir)
	require.NoError(t, err)
	assert.Equal(t, s.Kept, back.Kept)
	assert.True(t, next.Equal(*back.NextRun))
}

func TestStatusNullNextRun(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, Write(dir, Status{Result: "failed", Error: "boom"}))
	b, err := os.ReadFile(filepath.Join(dir, "backup.json"))
	require.NoError(t, err)
	assert.Contains(t, string(b), `"next_run": null`)
	assert.Contains(t, string(b), `"last_success": null`)
	assert.Contains(t, string(b), `"error": "boom"`)
}
