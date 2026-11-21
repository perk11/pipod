// Package state manages pipod's host-side state directory (~/.pipod): making
// sure the directories behind every bind mount exist and are owned by the user,
// and seeding agent config from the host's own agent installation.
package state

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/perk11/pipod/internal/layout"
)

// Host is the host environment state preparation acts in.
type Host struct {
	// Out receives progress messages.
	Out io.Writer
	UID int
	GID int
	// Run executes a host command (sudo, when ownership needs repair), sending
	// what it prints on stderr to the given writer; nil discards it.
	Run func(stderr io.Writer, name string, args ...string) error
}

// Replaced in tests, which can't count on having a second filesystem.
var rename = os.Rename

// MigrateLegacy moves state from its pre-split location (~/.pi/pipod, inside
// the host's own pi config) to ~/.pipod, once.
func MigrateLegacy(home string, h Host) error {
	current, legacy := layout.StateDir(home), layout.LegacyStateDir(home)
	if exists(current) || !isDir(legacy) {
		return nil
	}
	fmt.Fprintf(h.Out, "pipod: relocating state %s -> %s\n", legacy, current)
	err := rename(legacy, current)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	// The two are on different filesystems (say ~/.pi is a symlink to another
	// disk), where nothing can be renamed across. The copy is made under
	// another name first, so that one cut short is never taken for migrated
	// state, and the original is only removed once the copy is in place.
	staging := current + ".migrating"
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := h.Run(h.Out, "cp", "-a", legacy, staging); err != nil {
		return fmt.Errorf("copying %s to %s: %w", legacy, staging, err)
	}
	if err := os.Rename(staging, current); err != nil {
		return err
	}
	if err := os.RemoveAll(legacy); err != nil {
		fmt.Fprintf(h.Out, "pipod: warning: state was copied to %s, but the old copy couldn't be removed: %v\n", current, err)
	}
	return nil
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
	fi, err := os.Stat(path)
	if err == nil && fi.Mode().IsRegular() {
		return nil
	}
	// Docker creates a missing bind source as a directory, even one that was to
	// be mounted as a file. Only an empty directory is removed, so nothing a
	// user put there is lost.
	if err == nil && fi.IsDir() {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("a file belongs where this directory is: %w", err)
		}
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
