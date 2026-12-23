package snapshot

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
)

// checkArchive returns an error unless b is a whole gzipped tar archive
// with at least one entry. A volume copy is saved as it comes, so this is
// what tells an archive from, say, a build log compose printed instead.
func checkArchive(b []byte) error {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	entries := 0
	for {
		_, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return err
		}
		entries++
	}
	// Read the rest, so gzip checks its checksum.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return err
	}
	if entries == 0 {
		return errors.New("no entries")
	}
	return nil
}
