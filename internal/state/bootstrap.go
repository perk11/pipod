package state

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/perk11/pipod/internal/layout"
)

// Inside the container the host's loopback is the container's own, so config
// pointing at a locally served model or gateway is rewritten to the name that
// reaches the host.
var loopback = regexp.MustCompile(`localhost|127\.0\.0\.1`)

// bootstrap copies the agent's essential config from the host's own agent
// directory into dstDir. Only missing files are copied, so anything already
// there (including files the agent changed inside a container) is preserved.
func bootstrap(l layout.Layout, dstDir string, out io.Writer) error {
	for _, name := range l.Spec.BootstrapFiles {
		src, dst := filepath.Join(l.HostConfigDir, name), filepath.Join(dstDir, name)
		if exists(dst) {
			continue
		}
		defaults := l.Spec.BootstrapTOML[name]
		info, err := os.Stat(src)
		if err != nil {
			if len(defaults) == 0 {
				continue
			}
			if !os.IsNotExist(err) {
				return err
			}
		}
		var data []byte
		mode := os.FileMode(0o600)
		if info != nil {
			if !info.Mode().IsRegular() {
				continue
			}
			fmt.Fprintf(out, "Using %s for %s\n", src, dst)
			mode = info.Mode().Perm()
			data, err = os.ReadFile(src)
			if err != nil {
				return err
			}
		}
		if len(defaults) > 0 {
			keys := tomlRootKeys(data)
			var prefix bytes.Buffer
			for _, d := range defaults {
				if !keys[d.Key] && !keys[d.Alternative] {
					fmt.Fprintf(&prefix, "%s = %q\n", d.Key, d.Value)
				}
			}
			data = append(prefix.Bytes(), data...)
		}
		if err := writeForContainer(dst, data, mode); err != nil {
			return err
		}
	}
	for _, name := range l.Spec.BootstrapDirs {
		if err := bootstrapDir(filepath.Join(l.HostConfigDir, name), filepath.Join(dstDir, name)); err != nil {
			return err
		}
	}
	return nil
}

// TOML root assignments precede the first table. Prepend defaults so they
// cannot accidentally become part of a project or profile section.
func tomlRootKeys(data []byte) map[string]bool {
	keys := make(map[string]bool)
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			break
		}
		if key, _, ok := strings.Cut(line, "="); ok {
			keys[strings.Trim(strings.TrimSpace(key), `"'`)] = true
		}
	}
	return keys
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
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return writeForContainer(out, data, info.Mode().Perm())
	})
}

// Rewrite loopback addresses only in text files, preserving binary assets.
func writeForContainer(dst string, data []byte, mode os.FileMode) error {
	if !bytes.ContainsRune(data, 0) {
		data = loopback.ReplaceAll(data, []byte(layout.HostAlias))
	}
	// Another container may have bootstrapped the shared config concurrently.
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	// The umask can narrow the mode. Keep source permissions exactly.
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}
