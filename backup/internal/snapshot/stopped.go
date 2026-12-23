package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The stopped file lists the services a backup has stopped for a copy and
// not yet started again, one name per line. A backup that dies during a
// copy (a crash, a reboot) leaves it behind, and the next start of the
// backup service starts them with StartStopped: compose stop survives a
// reboot, so they would otherwise stay down.

// StartStopped starts the services listed in the stopped file at path and
// drops each one that started from it. It returns the ones it started. A
// missing file means there is nothing to do.
func StartStopped(ctx context.Context, c Compose, path string) ([]string, error) {
	names, err := readStopped(path)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	var started, left []string
	var errs []error
	for _, svc := range names {
		if err := c.Start(ctx, svc); err != nil {
			errs = append(errs, fmt.Errorf("start %s: %w", svc, err))
			left = append(left, svc)
			continue
		}
		started = append(started, svc)
	}
	if err := writeStopped(path, left); err != nil {
		errs = append(errs, err)
	}
	return started, errors.Join(errs...)
}

// markStopped adds svc to the stopped file.
func markStopped(path, svc string) error {
	names, err := readStopped(path)
	if err != nil {
		return err
	}
	if contains(names, svc) {
		return nil
	}
	return writeStopped(path, append(names, svc))
}

// unmarkStopped drops svc from the stopped file.
func unmarkStopped(path, svc string) error {
	names, err := readStopped(path)
	if err != nil {
		return err
	}
	var left []string
	for _, n := range names {
		if n != svc {
			left = append(left, n)
		}
	}
	return writeStopped(path, left)
}

func readStopped(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("stopped services: %w", err)
	}
	return strings.Fields(string(b)), nil
}

// writeStopped replaces the stopped file through a temp file and a rename,
// or removes it when names is empty.
func writeStopped(path string, names []string) error {
	if len(names) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("stopped services: %w", err)
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("stopped services: %w", err)
	}
	_, err = tmp.WriteString(strings.Join(names, "\n") + "\n")
	if serr := tmp.Sync(); err == nil {
		err = serr
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("stopped services: %w", err)
	}
	return nil
}
