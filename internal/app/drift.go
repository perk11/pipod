package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/layout"
)

// confirmRecreateIfDrifted compares an existing container's mounts with what
// pipod would create today. Mounts are fixed at creation, so a container made
// by an older pipod, or before a config override was added or removed, keeps
// its old layout until recreated. If they differ, the user decides whether to
// recreate now. Recreating discards what was installed in the container, so
// it takes someone at a terminal to say so: input from anywhere else is the
// session's, and is neither read nor taken for consent.
func (a *App) confirmRecreateIfDrifted(ctx context.Context, l layout.Layout, mounts []docker.Bind) (bool, error) {
	missing, extra := mountDrift(l.Binds(isDir(l.OverrideDir)), mounts, l.Manages)
	if len(missing) == 0 && len(extra) == 0 {
		return false, nil
	}
	name := l.ContainerName
	a.say("Configuration for %s is out of date:", name)
	for _, m := range missing {
		a.say("missing mount: %s", m)
	}
	for _, m := range extra {
		a.say("  extra mount: %s", m)
	}
	kind := "container"
	if a.VM != nil {
		kind = "VM"
	}
	a.say("Recreating applies the new config but discards anything installed inside the %s (apt/npm packages, etc.).", kind)
	if !a.StdinIsTerminal {
		a.warn("warning: not asking whether to recreate %s, because stdin is not a terminal.", name)
		a.say("Keeping %s; the new config will not take effect this run (use %s -r to force).", name, a.program())
		return false, nil
	}
	fmt.Fprintf(a.Stderr, "Recreate %s? (Y/n) ", name)
	answer, err := readLine(ctx, a.Stdin)
	closed := errors.Is(err, io.EOF)
	if err != nil && !closed {
		return false, err
	}
	if closed {
		// Nothing was typed, so the prompt's line is still open.
		fmt.Fprintln(a.Stderr)
	}
	answer = strings.TrimSpace(answer)
	if closed || strings.HasPrefix(answer, "n") || strings.HasPrefix(answer, "N") {
		a.say("Keeping %s; the new config will not take effect this run (use %s -r to force).", name, a.program())
		return false, nil
	}
	return true, nil
}

// mountDrift returns the expected mounts absent from the container and the
// container's managed mounts that are no longer expected. A container
// reporting no managed mounts at all is treated as unknown rather than
// drifted.
func mountDrift(expected, actual []docker.Bind, managed func(dest string) bool) (missing, extra []string) {
	format := func(b docker.Bind) string { return b.Source + " -> " + b.Dest }
	want := map[string]bool{}
	for _, b := range expected {
		want[format(b)] = true
	}
	have := map[string]bool{}
	for _, b := range actual {
		if managed(b.Dest) {
			have[format(b)] = true
		}
	}
	if len(have) == 0 {
		return nil, nil
	}
	for m := range want {
		if !have[m] {
			missing = append(missing, m)
		}
	}
	for m := range have {
		if !want[m] {
			extra = append(extra, m)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return missing, extra
}

// readLine reads one line, or fails with io.EOF if the input ends before
// there is anything to read. It reads a byte at a time so nothing past the
// newline is consumed: the rest of stdin belongs to the session that runs
// next. The read is abandoned if ctx ends, so Ctrl-C works at the prompt.
func readLine(ctx context.Context, r io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		var line []byte
		buf := make([]byte, 1)
		for {
			n, err := r.Read(buf)
			if n == 1 {
				if buf[0] == '\n' {
					break
				}
				line = append(line, buf[0])
			}
			if err != nil {
				if len(line) == 0 {
					done <- result{err: io.EOF}
					return
				}
				break
			}
		}
		done <- result{line: string(line)}
	}()
	select {
	case res := <-done:
		return res.line, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
