// Package images embeds the Docker build context of every agent image, so the
// pipod binary is self-contained and doesn't need its source checkout at runtime.
package images

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
)

//go:embed all:pi all:claude all:codex all:junie
var contexts embed.FS

// Has reports whether a build context exists for the agent key.
func Has(key string) bool {
	_, err := fs.Stat(contexts, path.Join(key, "Dockerfile"))
	return err == nil
}

// WriteContext materializes the agent's build context into a fresh temporary
// directory. The caller removes it with cleanup once the build is done.
func WriteContext(key string) (dir string, cleanup func(), err error) {
	if !Has(key) {
		return "", nil, fmt.Errorf("no image definition for agent %q", key)
	}
	sub, err := fs.Sub(contexts, key)
	if err != nil {
		return "", nil, err
	}
	dir, err = os.MkdirTemp("", "pipod-build-"+key+"-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	if err := os.CopyFS(dir, sub); err != nil {
		cleanup()
		return "", nil, err
	}
	return dir, cleanup, nil
}
