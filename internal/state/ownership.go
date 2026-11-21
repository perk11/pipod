package state

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
)

// recoverOwnership chowns every entry under root that isn't owned by the user
// back to them. That covers both foreign-owned ancestors, which would block
// creating directories below them, and stale descendants left by an older
// mount layout. It needs passwordless sudo; without it the returned error
// carries the exact command for the user to run.
func recoverOwnership(root string, h Host) error {
	foreign := foreignEntries(root, h.UID)
	if len(foreign) == 0 {
		return nil
	}
	owner := fmt.Sprintf("%d:%d", h.UID, h.GID)
	if h.Run(nil, "sudo", "-n", "true") != nil {
		return fmt.Errorf("'%s' has root-owned entries; run: sudo chown -R %s \"%s\"", root, owner, root)
	}
	for _, entry := range foreign {
		if err := h.Run(h.Out, "sudo", "chown", "-R", owner, entry); err != nil {
			return fmt.Errorf("chown %s: %w", entry, err)
		}
	}
	return nil
}

// foreignEntries lists the topmost entries under root not owned by uid. It
// doesn't descend into them: chown -R covers their contents, which may not
// even be readable.
func foreignEntries(root string, uid int) []string {
	var found []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != uid {
			found = append(found, path)
			if d.IsDir() {
				return fs.SkipDir
			}
		}
		return nil
	})
	return found
}
