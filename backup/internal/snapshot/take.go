package snapshot

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
)

// Compose is what Take needs from the compose project (compose.Client).
type Compose interface {
	Config(ctx context.Context) (compose.Project, error)
	Exec(ctx context.Context, svc string, stdin io.Reader, cmd ...string) ([]byte, error)
	IsRunning(ctx context.Context, svc string) (bool, error)
	Stop(ctx context.Context, svc string) error
	Start(ctx context.Context, svc string) error
	TarOut(ctx context.Context, s compose.Snapshot) ([]byte, error)
	TarIn(ctx context.Context, s compose.Snapshot, archive []byte) error
}

// Result is a finished backup.
type Result struct {
	Dir      string // the backup folder
	Manifest Manifest
	Size     int64 // total size of its files
	Kept     int   // complete backups left after pruning
}

const (
	listDatabases = "SELECT datname FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres' ORDER BY datname"
	dumpTrailer   = "PostgreSQL database dump complete"
	partialSuffix = ".partial"
)

// Take writes a new backup into dir and prunes it to the newest keep. It
// writes into <name>.partial and renames the folder only after the manifest
// is on disk, so a complete folder is always whole. A failed run leaves its
// .partial folder for inspection; the next run removes it. A service
// stopped for a copy is listed in the stopped file (see StartStopped) while
// it is down.
func Take(ctx context.Context, c Compose, dir, commit string, keep int, now func() time.Time, stopped string) (Result, error) {
	start := now().UTC()
	name := start.Format("20060102-150405")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Result{}, err
	}
	if err := removePartials(dir); err != nil {
		return Result{}, err
	}
	final := filepath.Join(dir, name)
	if _, err := os.Stat(final); err == nil {
		return Result{}, fmt.Errorf("backup %s already exists", final)
	}
	proj, err := c.Config(ctx)
	if err != nil {
		return Result{}, err
	}
	partial := final + partialSuffix
	if err := os.Mkdir(partial, 0o700); err != nil {
		return Result{}, err
	}

	w := &writer{dir: partial}
	if err := dumpDatabases(ctx, c, proj, w); err != nil {
		return Result{}, err
	}
	for _, s := range proj.Snapshots {
		if err := copyVolume(ctx, c, s, w, stopped); err != nil {
			return Result{}, err
		}
	}

	m := Manifest{Created: start, Seconds: now().Sub(start).Seconds(), Commit: commit, Files: w.files}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Result{}, err
	}
	if _, err := w.write(manifestName, b); err != nil {
		return Result{}, err
	}
	if err := syncDir(partial); err != nil {
		return Result{}, err
	}
	if err := os.Rename(partial, final); err != nil {
		return Result{}, err
	}
	if err := syncDir(dir); err != nil {
		return Result{}, err
	}

	var size int64
	for _, f := range m.Files {
		size += f.Size
	}
	kept, err := prune(dir, keep)
	if err != nil {
		return Result{}, fmt.Errorf("backup %s written, pruning failed: %w", name, err)
	}
	return Result{Dir: final, Manifest: m, Size: size, Kept: kept}, nil
}

// dumpDatabases dumps the globals and every database of each running
// postgres service. A postgres service that isn't running is an error: a
// backup must not report success without its data.
func dumpDatabases(ctx context.Context, c Compose, p compose.Project, w *writer) error {
	for _, svc := range p.Postgres {
		running, err := c.IsRunning(ctx, svc)
		if err != nil {
			return err
		}
		if !running {
			return fmt.Errorf("postgres service %s is not running", svc)
		}
		globals, err := c.Exec(ctx, svc, nil, "pg_dumpall", "-U", "postgres", "--globals-only", "--no-role-passwords")
		if err != nil {
			return fmt.Errorf("dump globals of %s: %w", svc, err)
		}
		if err := w.addGzip(File{Name: "postgres-" + svc + "-globals.sql.gz", Kind: "postgres-globals", Service: svc}, globals); err != nil {
			return err
		}
		out, err := c.Exec(ctx, svc, nil, "psql", "-U", "postgres", "-tAc", listDatabases)
		if err != nil {
			return fmt.Errorf("list databases in %s: %w", svc, err)
		}
		for _, db := range strings.Fields(string(out)) {
			dump, err := c.Exec(ctx, svc, nil, "pg_dump", "-U", "postgres", "--create", "--clean", "--if-exists", db)
			if err != nil {
				return fmt.Errorf("dump %s/%s: %w", svc, db, err)
			}
			// A dump cut short (disk full, database stopped) lacks this line.
			if !bytes.Contains(lastBytes(dump, 200), []byte(dumpTrailer)) {
				return fmt.Errorf("dump %s/%s is incomplete", svc, db)
			}
			f := File{Name: "postgres-" + svc + "-" + db + ".sql.gz", Kind: "postgres", Service: svc, Database: db}
			if err := w.addGzip(f, dump); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyVolume archives one snapshot. A service marked Stop is stopped for
// the copy if it was running, and started again however the copy ends. It
// is in the stopped file from just before the stop until it has started.
func copyVolume(ctx context.Context, c Compose, s compose.Snapshot, w *writer, stopped string) (err error) {
	if s.Stop {
		running, rerr := c.IsRunning(ctx, s.Service)
		if rerr != nil {
			return rerr
		}
		if running {
			if merr := markStopped(stopped, s.Service); merr != nil {
				return merr
			}
			// Start even when Stop fails half way.
			defer func() {
				// A cancelled run must still bring the service back.
				sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				if serr := c.Start(sctx, s.Service); serr != nil {
					err = errors.Join(err, fmt.Errorf("start %s: %w", s.Service, serr))
					return // still listed, so the next start of the service tries again
				}
				if uerr := unmarkStopped(stopped, s.Service); uerr != nil {
					err = errors.Join(err, uerr)
				}
			}()
			if err := c.Stop(ctx, s.Service); err != nil {
				return fmt.Errorf("stop %s: %w", s.Service, err)
			}
		}
	}
	archive, err := c.TarOut(ctx, s)
	if err != nil {
		return fmt.Errorf("copy %s: %w", s.Name, err)
	}
	if err := checkArchive(archive); err != nil {
		return fmt.Errorf("volume %s: not a tar.gz archive (is the %s image missing? run make up first): %w", s.Name, s.Service, err)
	}
	// The archive is already gzipped by tar.
	_, err = w.addFile(File{Name: "volume-" + s.Name + ".tar.gz", Kind: "volume", Service: s.Service, Snapshot: s.Name}, archive)
	return err
}

// writer puts files into one backup folder and records them.
type writer struct {
	dir   string
	files []File
}

func (w *writer) addGzip(f File, data []byte) error {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	_, err := w.addFile(f, buf.Bytes())
	return err
}

func (w *writer) addFile(f File, data []byte) (File, error) {
	sum, err := w.write(f.Name, data)
	if err != nil {
		return f, err
	}
	f.Size, f.SHA256 = int64(len(data)), sum
	w.files = append(w.files, f)
	return f, nil
}

// write stores data under name through a temp file that is synced first,
// and returns its SHA-256.
func (w *writer) write(name string, data []byte) (string, error) {
	path := filepath.Join(w.dir, name)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

func lastBytes(b []byte, n int) []byte {
	if len(b) > n {
		return b[len(b)-n:]
	}
	return b
}

// removePartials deletes leftovers of earlier failed runs.
func removePartials(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), partialSuffix) {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// prune removes the oldest complete backups beyond keep (at least one is
// always kept) and returns how many are left.
func prune(dir string, keep int) (int, error) {
	names, err := List(dir)
	if err != nil {
		return 0, err
	}
	keep = max(keep, 1)
	for len(names) > keep {
		if err := os.RemoveAll(filepath.Join(dir, names[0])); err != nil {
			return len(names), err
		}
		names = names[1:]
	}
	return len(names), nil
}
