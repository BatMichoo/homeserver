// Package compose reads from a Docker Compose project what the backup
// service needs: which databases to dump, which volumes to copy, and which
// services a restore stops. It also runs the docker compose commands for it.
package compose

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Labels the project's services use to say what to back up.
const (
	labelBackup   = "homeserver.backup"
	labelRestore  = "homeserver.restore"
	labelSnapshot = "homeserver.snapshot"
	labelStop     = "homeserver.snapshot.stop"
	labelExclude  = "homeserver.snapshot.exclude"
)

// Snapshot is a folder inside a service's container that is copied as a
// tar archive.
type Snapshot struct {
	Name    string   // the PART name and archive name
	Service string   // the service that owns the volume
	Path    string   // folder inside the container
	Stop    bool     // stop the service during the copy
	Exclude []string // top-level entries left out (and kept on restore)
}

// Project is what a backup needs to know.
type Project struct {
	Postgres  []string   // services labelled homeserver.backup: postgres
	Snapshots []Snapshot // sorted by Name
	Running   []string   // long-running services a restore stops, sorted
}

type rawProject struct {
	Services map[string]struct {
		Restart  string            `json:"restart"`
		Profiles []string          `json:"profiles"`
		Labels   map[string]string `json:"labels"`
	} `json:"services"`
}

// Parse reads `docker compose config --format json` output.
func Parse(configJSON []byte) (Project, error) {
	var rp rawProject
	if err := json.Unmarshal(configJSON, &rp); err != nil {
		return Project{}, fmt.Errorf("compose config: %w", err)
	}
	var names []string
	for n := range rp.Services {
		names = append(names, n)
	}
	sort.Strings(names)

	var p Project
	seen := map[string]string{}
	for _, n := range names {
		s := rp.Services[n]
		isPostgres := s.Labels[labelBackup] == "postgres"
		if isPostgres {
			p.Postgres = append(p.Postgres, n)
		}
		if v := s.Labels[labelSnapshot]; v != "" {
			name, path, ok := strings.Cut(v, ":")
			if !ok || name == "" || path == "" {
				return Project{}, fmt.Errorf("service %s: %s %q must be <name>:<path>", n, labelSnapshot, v)
			}
			if other, dup := seen[name]; dup {
				return Project{}, fmt.Errorf("service %s: snapshot name %q already used by %s", n, name, other)
			}
			seen[name] = n
			snap := Snapshot{Name: name, Service: n, Path: path, Stop: s.Labels[labelStop] == "true"}
			if ex := strings.Fields(s.Labels[labelExclude]); len(ex) > 0 {
				snap.Exclude = ex
			}
			p.Snapshots = append(p.Snapshots, snap)
		}
		if s.Restart != "no" && len(s.Profiles) == 0 && s.Labels[labelRestore] != "keep" && !isPostgres {
			p.Running = append(p.Running, n)
		}
	}
	sort.Slice(p.Snapshots, func(i, j int) bool { return p.Snapshots[i].Name < p.Snapshots[j].Name })
	return p, nil
}
