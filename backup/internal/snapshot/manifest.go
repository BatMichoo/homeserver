// Package snapshot takes backups of the databases and volumes a compose
// project labels, and lists and prunes them. A backup is one dated folder.
package snapshot

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"time"
)

// manifestName is the last file written into a backup.
const manifestName = "manifest.json"

// File is one file of a backup.
type File struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	Kind     string `json:"kind"` // "postgres-globals" | "postgres" | "volume"
	Service  string `json:"service"`
	Database string `json:"database,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
}

// Manifest describes a backup. It is written last, so a folder with a
// manifest is a whole backup.
type Manifest struct {
	Created time.Time `json:"created"`
	Seconds float64   `json:"seconds"`
	Commit  string    `json:"commit"`
	Files   []File    `json:"files"`
}

// folderName matches the name of a complete backup folder.
var folderName = regexp.MustCompile(`^\d{8}-\d{6}$`)

// ReadManifest reads a manifest.json.
func ReadManifest(path string) (Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// List returns the names of the complete backup folders in dir, oldest
// first. Anything else in dir (partial folders, the deployer's dumps) is
// ignored. A missing dir has no backups.
func List(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && folderName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}
