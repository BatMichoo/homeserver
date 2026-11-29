// Package live gathers how the server is doing right now for the
// dashboard (public/live.json): memory, CPU load, free disk space and the
// state of each container. The deployer writes it every minute. Anything
// that can't be read is left out rather than failing the rest.
package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BatMichoo/homeserver/deploy/internal/run"
)

// Live is public/live.json, version 1. Nothing secret in it: numbers and
// service names.
type Live struct {
	Version    int         `json:"version"`
	UpdatedAt  time.Time   `json:"updated_at"`
	Memory     *Memory     `json:"memory,omitempty"`
	Load       []float64   `json:"load,omitempty"` // 1, 5 and 15 minutes
	CPUs       int         `json:"cpus,omitempty"`
	Disks      []DiskSpace `json:"disks,omitempty"`
	Containers []Container `json:"containers,omitempty"`
}

// Memory is in bytes.
type Memory struct {
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
}

// DiskSpace is a drive's size and free space, in bytes.
type DiskSpace struct {
	Name  string `json:"name"`
	Total uint64 `json:"total"`
	Free  uint64 `json:"free"`
}

// Container is one of the project's containers, as Docker reports it.
type Container struct {
	Service   string    `json:"service"`
	State     string    `json:"state"`            // running, restarting, exited, ...
	Health    string    `json:"health,omitempty"` // healthy, unhealthy, starting
	Restarts  int       `json:"restarts"`
	StartedAt time.Time `json:"started_at"`
	ExitCode  int       `json:"exit_code"`
}

// Disk is a drive to report, by a path on it.
type Disk struct {
	Name, Path string
}

// Sources is where Collect reads from.
type Sources struct {
	Proc    string // /proc (the host's, even in a container)
	Disks   []Disk // the first of several on the same drive is kept
	Docker  run.Runner
	Project func(context.Context) (string, error) // the compose project's name
}

// Collect reads everything it can, as of now.
func Collect(ctx context.Context, src Sources, now time.Time) Live {
	l := Live{Version: 1, UpdatedAt: now.UTC()}
	l.Memory = memory(filepath.Join(src.Proc, "meminfo"))
	l.Load = load(filepath.Join(src.Proc, "loadavg"))
	l.CPUs = cpus(filepath.Join(src.Proc, "cpuinfo"))
	l.Disks = disks(src.Disks)
	l.Containers = containers(ctx, src)
	return l
}

// Write writes dir/public/live.json, replacing it whole.
func Write(dir string, l Live) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "public", "live.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".live-*")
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
	return os.Rename(tmp.Name(), path)
}

func memory(path string) *Memory {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	kb := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 {
			if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				kb[strings.TrimSuffix(f[0], ":")] = n
			}
		}
	}
	total, ok1 := kb["MemTotal"]
	avail, ok2 := kb["MemAvailable"]
	if !ok1 || !ok2 {
		return nil
	}
	return &Memory{Total: total * 1024, Available: avail * 1024}
}

func load(path string) []float64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return nil
	}
	out := make([]float64, 0, 3)
	for _, s := range f[:3] {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func cpus(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "processor") {
			n++
		}
	}
	return n
}

func disks(list []Disk) []DiskSpace {
	var out []DiskSpace
	seen := map[uint64]bool{}
	for _, d := range list {
		var st syscall.Stat_t
		if err := syscall.Stat(d.Path, &st); err != nil {
			continue
		}
		if seen[uint64(st.Dev)] {
			continue
		}
		var fs syscall.Statfs_t
		if err := syscall.Statfs(d.Path, &fs); err != nil {
			continue
		}
		seen[uint64(st.Dev)] = true
		bs := uint64(fs.Bsize)
		out = append(out, DiskSpace{Name: d.Name, Total: fs.Blocks * bs, Free: fs.Bavail * bs})
	}
	return out
}

// inspectFormat is one tab-separated line per container.
const inspectFormat = `{{index .Config.Labels "com.docker.compose.service"}}	{{.State.Status}}	{{if .State.Health}}{{.State.Health.Status}}{{end}}	{{.RestartCount}}	{{.State.StartedAt}}	{{.State.ExitCode}}`

func containers(ctx context.Context, src Sources) []Container {
	if src.Docker == nil || src.Project == nil {
		return nil
	}
	project, err := src.Project(ctx)
	if err != nil || project == "" {
		return nil
	}
	ids, err := src.Docker.Run(ctx, "", nil, "docker", "ps", "-aq", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return nil
	}
	list := strings.Fields(string(ids))
	if len(list) == 0 {
		return nil
	}
	out, err := src.Docker.Run(ctx, "", nil, "docker", append([]string{"inspect", "--format", inspectFormat}, list...)...)
	if err != nil {
		return nil
	}
	var cs []Container
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 || f[0] == "" {
			continue
		}
		c := Container{Service: f[0], State: f[1], Health: f[2]}
		c.Restarts, _ = strconv.Atoi(f[3])
		c.StartedAt, _ = time.Parse(time.RFC3339Nano, f[4])
		c.ExitCode, _ = strconv.Atoi(f[5])
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Service < cs[j].Service })
	return cs
}
