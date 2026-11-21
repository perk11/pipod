// Package state manages pipod's host-side state directory (~/.pipod): making
// sure the directories behind every bind mount exist and are owned by the user,
// and seeding agent config from the host's own agent installation.
package state

import (
	"fmt"
	"io"
	"os"

	"github.com/perk11/pipod/internal/layout"
)

// Host is the host environment state preparation acts in.
type Host struct {
	// Out receives progress messages.
	Out io.Writer
	UID int
	GID int
	// Run executes a host command (sudo, when ownership needs repair).
	Run func(name string, args ...string) error
}

// MigrateLegacy moves state from its pre-split location (~/.pi/pipod, inside
// the host's own pi config) to ~/.pipod, once.
func MigrateLegacy(home string, out io.Writer) error {
	current, legacy := layout.StateDir(home), layout.LegacyStateDir(home)
	if exists(current) || !isDir(legacy) {
		return nil
	}
	fmt.Fprintf(out, "pipod: relocating state %s -> %s\n", legacy, current)
	return os.Rename(legacy, current)
}

// Prepare gets the host side ready for the container to be created or started.
//
// It must run before every `docker run` and `docker start`, not just the first:
// Docker creates missing bind-mount sources as root, which makes them
// unwritable by the in-container user. That happens on first creation, and
// again whenever a container is reused after its state tree was deleted.
func Prepare(l layout.Layout, h Host) error {
	if err := recoverOwnership(l.StateDir, h); err != nil {
		return err
	}
	dirs := append([]string{l.SharedConfigDir, l.AgentDir}, l.DataDirs()...)
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for _, file := range l.DataFiles() {
		if err := ensureFile(file); err != nil {
			return err
		}
	}
	targets := []string{l.SharedConfigDir}
	if isDir(l.OverrideDir) {
		targets = append(targets, l.OverrideDir)
	}
	for _, target := range targets {
		if err := bootstrap(l.HostConfigDir, target, l.Spec.BootstrapFiles, l.Spec.BootstrapDirs, h.Out); err != nil {
			return err
		}
	}
	return nil
}

func ensureFile(path string) error {
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
