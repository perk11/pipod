package state

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/perk11/pipod/internal/layout"
)

// Inside the container the host's loopback is the container's own, so config
// pointing at a locally served model or gateway is rewritten to the name that
// reaches the host.
var loopback = regexp.MustCompile(`localhost|127\.0\.0\.1`)

// bootstrap copies the agent's essential config from the host's own agent
// directory into dstDir. Only missing files are copied, so anything already
// there (including files the agent changed inside a container) is preserved.
func bootstrap(srcDir, dstDir string, files, dirs []string, out io.Writer) error {
	for _, name := range files {
		src, dst := filepath.Join(srcDir, name), filepath.Join(dstDir, name)
		if exists(dst) || !isRegular(src) {
			continue
		}
		fmt.Fprintf(out, "Using %s for %s\n", src, dst)
		if err := copyForContainer(src, dst); err != nil {
			return err
		}
	}
	for _, name := range dirs {
		if err := bootstrapDir(filepath.Join(srcDir, name), filepath.Join(dstDir, name)); err != nil {
			return err
		}
	}
	return nil
}

func bootstrapDir(src, dst string) error {
	if !isDir(src) {
		return nil
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if exists(out) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return copyForContainer(path, out)
	})
}

// copyForContainer copies src to dst with its permissions, rewriting loopback
// addresses in text files. Binary files are copied byte for byte so packaged
// skills and extensions aren't corrupted.
func copyForContainer(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if !bytes.ContainsRune(data, 0) {
		data = loopback.ReplaceAll(data, []byte(layout.HostAlias))
	}
	mode := info.Mode().Perm()
	if err := os.WriteFile(dst, data, mode); err != nil {
		return err
	}
	// WriteFile's mode is subject to the umask; credentials must keep theirs exactly.
	return os.Chmod(dst, mode)
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}
