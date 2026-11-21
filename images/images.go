// Package images embeds the Dockerfile of every agent image, so the pipod
// binary is self-contained and doesn't need its source checkout at runtime.
package images

import (
	"embed"
	"fmt"
	"path"
)

// Only the Dockerfiles: they are built from stdin, without a build context, so
// no other file under images/ could reach an image.
//
//go:embed */Dockerfile
var dockerfiles embed.FS

// Dockerfile returns the image definition for the agent key.
func Dockerfile(key string) ([]byte, error) {
	data, err := dockerfiles.ReadFile(path.Join(key, "Dockerfile"))
	if err != nil {
		return nil, fmt.Errorf("no image definition for agent %q", key)
	}
	return data, nil
}
