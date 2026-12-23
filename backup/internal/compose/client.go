package compose

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BatMichoo/homeserver/backup/internal/run"
)

// Client runs docker compose in the checkout.
type Client struct {
	R   run.Runner
	Dir string // the checkout
}

// tarInScript empties the folder ($1) except the entries named after it,
// then unpacks the archive from stdin.
const tarInScript = `set -e
p=$1; shift
for e in "$p"/* "$p"/.[!.]* "$p"/..?*; do
  if [ ! -e "$e" ] && [ ! -L "$e" ]; then continue; fi
  n=${e##*/}
  for x in "$@"; do
    if [ "$n" = "$x" ]; then continue 2; fi
  done
  rm -rf -- "$e"
done
tar xzf - --numeric-owner -p -C "$p"`

func (c Client) files() []string {
	args := []string{"-f", filepath.Join(c.Dir, "docker-compose.yaml")}
	override := filepath.Join(c.Dir, ".deploy", "override.yaml")
	if _, err := os.Stat(override); err == nil || !errors.Is(err, fs.ErrNotExist) {
		// An unreadable override is passed too, so compose fails loudly.
		args = append(args, "-f", override)
	}
	return args
}

func (c Client) compose(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	full := append([]string{"compose", "--project-directory", c.Dir}, c.files()...)
	return c.R.Run(ctx, c.Dir, stdin, "docker", append(full, args...)...)
}

// Config reads the project's labels (no profiles, so opt-in services are
// left out).
func (c Client) Config(ctx context.Context) (Project, error) {
	out, err := c.compose(ctx, nil, "config", "--format", "json")
	if err != nil {
		return Project{}, err
	}
	return Parse(out)
}

// Exec runs a command in a running service.
func (c Client) Exec(ctx context.Context, svc string, stdin io.Reader, cmd ...string) ([]byte, error) {
	return c.compose(ctx, stdin, append([]string{"exec", "-T", svc}, cmd...)...)
}

// IsRunning is true when the service has a running container.
func (c Client) IsRunning(ctx context.Context, svc string) (bool, error) {
	out, err := c.compose(ctx, nil, "ps", "-q", "--status", "running", svc)
	return strings.TrimSpace(string(out)) != "", err
}

// Stop stops a service.
func (c Client) Stop(ctx context.Context, svc string) error {
	_, err := c.compose(ctx, nil, "stop", svc)
	return err
}

// Start starts a service that was stopped.
func (c Client) Start(ctx context.Context, svc string) error {
	_, err := c.compose(ctx, nil, "start", svc)
	return err
}

// TarOut returns the snapshot's folder as a gzipped tar archive, read by a
// throwaway container as root with the service's volumes.
func (c Client) TarOut(ctx context.Context, s Snapshot) ([]byte, error) {
	args := []string{"run", "--rm", "--no-deps", "-T", "--user", "0", "--entrypoint", "tar",
		s.Service, "czf", "-", "--numeric-owner", "-C", s.Path}
	for _, e := range s.Exclude {
		args = append(args, "--exclude=./"+e)
	}
	return c.compose(ctx, nil, append(args, ".")...)
}

// TarIn replaces the snapshot's folder with the archive: everything at its
// top level goes, except the excluded entries, then the archive is unpacked.
func (c Client) TarIn(ctx context.Context, s Snapshot, archive []byte) error {
	args := []string{"run", "--rm", "--no-deps", "-T", "--user", "0", "--entrypoint", "sh",
		s.Service, "-c", tarInScript, "sh", s.Path}
	args = append(args, s.Exclude...)
	_, err := c.compose(ctx, bytes.NewReader(archive), args...)
	return err
}
