package snapshot

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
)

// PartDB is the restore part that holds the databases. The other parts are
// the snapshot names.
const PartDB = "db"

// Verify checks a backup folder against its manifest: every file it lists
// is there with the same size and SHA-256. It changes nothing.
func Verify(dir string) (Manifest, error) {
	m, err := ReadManifest(filepath.Join(dir, manifestName))
	if err != nil {
		return Manifest{}, err
	}
	for _, f := range m.Files {
		if f.Name != filepath.Base(f.Name) || f.Name == manifestName {
			return Manifest{}, fmt.Errorf("manifest lists a bad file name %q", f.Name)
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil {
			return Manifest{}, fmt.Errorf("backup file missing: %w", err)
		}
		if int64(len(b)) != f.Size {
			return Manifest{}, fmt.Errorf("%s is %d bytes, the manifest says %d", f.Name, len(b), f.Size)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return Manifest{}, fmt.Errorf("%s does not match its SHA-256 in the manifest", f.Name)
		}
	}
	return m, nil
}

// Restore puts the backup in dir back. part is "" for everything, PartDB
// for the databases, or one snapshot name. It checks the backup first and
// changes nothing if it doesn't match its manifest. It stops the services
// that use the data and leaves them stopped: the caller starts the stack.
func Restore(ctx context.Context, c Compose, dir, part string) error {
	m, err := Verify(dir)
	if err != nil {
		return err
	}
	proj, err := c.Config(ctx)
	if err != nil {
		return err
	}
	plan, err := planRestore(m, proj, part)
	if err != nil {
		return err
	}

	// A volume file that isn't an archive would empty the volume and fail
	// to unpack, so they are all checked before anything is stopped.
	for _, v := range plan.volumes {
		archive, err := os.ReadFile(filepath.Join(dir, v.file.Name))
		if err != nil {
			return err
		}
		if err := checkArchive(archive); err != nil {
			return fmt.Errorf("%s: not a tar.gz archive: %w", v.file.Name, err)
		}
	}

	// The databases load through their service, so it must be up before
	// anything else is stopped.
	for _, svc := range plan.postgres {
		running, err := c.IsRunning(ctx, svc)
		if err != nil {
			return err
		}
		if !running {
			return fmt.Errorf("postgres service %s is not running; start it first", svc)
		}
	}
	for _, svc := range plan.stop {
		running, err := c.IsRunning(ctx, svc)
		if err != nil {
			return err
		}
		if !running {
			continue
		}
		if err := c.Stop(ctx, svc); err != nil {
			return fmt.Errorf("stop %s: %w", svc, err)
		}
	}

	for _, f := range plan.globals {
		sql, err := readGzip(filepath.Join(dir, f.Name))
		if err != nil {
			return err
		}
		// Without ON_ERROR_STOP: roles that already exist only print an error.
		// Terse errors keep SQL and row data out of the error (and the logs).
		_, err = c.Exec(ctx, f.Service, bytes.NewReader(dropPostgresRole(sql)), "psql", "-U", "postgres", "-d", "postgres", "-v", "VERBOSITY=terse")
		if err != nil {
			return fmt.Errorf("load globals of %s: %w", f.Service, err)
		}
	}
	for _, f := range plan.databases {
		sql, err := readGzip(filepath.Join(dir, f.Name))
		if err != nil {
			return err
		}
		// The dump drops and re-creates its own database.
		_, err = c.Exec(ctx, f.Service, bytes.NewReader(sql), "psql", "-U", "postgres", "-d", "postgres", "-v", "VERBOSITY=terse", "-v", "ON_ERROR_STOP=1")
		if err != nil {
			return fmt.Errorf("load %s/%s: %w", f.Service, f.Database, err)
		}
	}
	for _, v := range plan.volumes {
		archive, err := os.ReadFile(filepath.Join(dir, v.file.Name))
		if err != nil {
			return err
		}
		if err := c.TarIn(ctx, v.snap, archive); err != nil {
			return fmt.Errorf("restore %s: %w", v.snap.Name, err)
		}
	}
	return nil
}

// CheckPart says whether part ("" for everything) can be restored from a
// backup with manifest m into the project. It only reads the project's
// config: nothing is stopped or loaded.
func CheckPart(ctx context.Context, c Compose, m Manifest, part string) error {
	proj, err := c.Config(ctx)
	if err != nil {
		return err
	}
	_, err = planRestore(m, proj, part)
	return err
}

// restorePlan is what one restore loads and stops.
type restorePlan struct {
	postgres  []string // services the dumps load into
	stop      []string // services stopped first (if running)
	globals   []File
	databases []File
	volumes   []volumeFile
}

type volumeFile struct {
	file File
	snap compose.Snapshot
}

// planRestore picks the backup's files for part and the services to stop.
// A part the project doesn't have, or one the backup lacks, is an error.
func planRestore(m Manifest, proj compose.Project, part string) (restorePlan, error) {
	snaps := map[string]compose.Snapshot{}
	valid := []string{PartDB}
	for _, s := range proj.Snapshots {
		snaps[s.Name] = s
		valid = append(valid, s.Name)
	}
	if _, ok := snaps[part]; part != "" && part != PartDB && !ok {
		return restorePlan{}, fmt.Errorf("unknown part %q: want one of %s", part, strings.Join(valid, ", "))
	}

	var p restorePlan
	for _, f := range m.Files {
		switch f.Kind {
		case "postgres-globals", "postgres":
			if part != "" && part != PartDB {
				continue
			}
			if f.Kind == "postgres-globals" {
				p.globals = append(p.globals, f)
			} else {
				p.databases = append(p.databases, f)
			}
			if !contains(p.postgres, f.Service) {
				p.postgres = append(p.postgres, f.Service)
			}
		case "volume":
			if part != "" && part != f.Snapshot {
				continue
			}
			s, ok := snaps[f.Snapshot]
			if !ok {
				return restorePlan{}, fmt.Errorf("the backup has snapshot %q, which the project doesn't label; restore the other parts one by one", f.Snapshot)
			}
			p.volumes = append(p.volumes, volumeFile{file: f, snap: s})
		default:
			return restorePlan{}, fmt.Errorf("%s has unknown kind %q", f.Name, f.Kind)
		}
	}
	switch {
	case part == PartDB && len(p.databases)+len(p.globals) == 0:
		return restorePlan{}, errors.New("the backup has no databases")
	case part != "" && part != PartDB && len(p.volumes) == 0:
		return restorePlan{}, fmt.Errorf("the backup has no %s", part)
	}

	if part == "" || part == PartDB {
		p.stop = append(p.stop, proj.Running...)
	}
	// A volume's owner is stopped too, even when a restore wouldn't stop it
	// otherwise (a profiled service someone started).
	for _, v := range p.volumes {
		if !contains(p.stop, v.snap.Service) && !contains(p.postgres, v.snap.Service) {
			p.stop = append(p.stop, v.snap.Service)
		}
	}
	return p, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func readGzip(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return b, nil
}

// dropPostgresRole removes the globals' lines that create and alter the
// postgres role: it exists already and is the one running the restore.
func dropPostgresRole(sql []byte) []byte {
	var out bytes.Buffer
	for _, line := range bytes.SplitAfter(sql, []byte("\n")) {
		t := strings.TrimSpace(string(line))
		if t == "CREATE ROLE postgres;" || strings.HasPrefix(t, "ALTER ROLE postgres ") {
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}
