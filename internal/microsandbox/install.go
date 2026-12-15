package microsandbox

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const version = "0.8.5"

type release struct {
	archive, library      string
	binarySHA, librarySHA string
}

// SHA-256 of the two unpacked files from the upstream v0.8.5 release.
// Check both before execution, including on offline cache hits.
var releases = map[string]release{
	"linux-amd64": {
		"linux-x86_64", "libkrunfw.so.5.6.1",
		"961758fc374ebf20973ccef68245beb7f06f87bc553027e2103e50d51fc73637",
		"2b7ac057570c7b83ea418ddb88e5b6f1767427c3bf341837cc47123fdc83e161",
	},
	"linux-arm64": {
		"linux-aarch64", "libkrunfw.so.5.6.1",
		"daa3339b6000ad9ee567c864208a4951fd85cc97d085cae72ed9797cec5e5345",
		"ac2410a99957b2737cc96600cb78e265e98c5cbad454313d2832db0970111b4b",
	},
	"darwin-arm64": {
		"darwin-aarch64", "libkrunfw.5.dylib",
		"fded4dd9bfd43f029b627fc3579809b9fc755db2918e6f17f94e381e6e6910cc",
		"0577bf422af7c3d080b52ae25dce0d0f2a365139af34fd0870e4632f60d93384",
	},
}

const platform = runtime.GOOS + "-" + runtime.GOARCH

func RuntimeDir(stateDir string) string {
	return filepath.Join(stateDir, "bin")
}

func Install(ctx context.Context, dir string, log io.Writer) error {
	r, ok := releases[platform]
	if !ok {
		return fmt.Errorf("no Microsandbox %s release for %s", version, platform)
	}
	url := "https://github.com/superradcompany/microsandbox/releases/download/v" + version + "/microsandbox-" + r.archive + ".tar.gz"
	return r.install(ctx, dir, url, log)
}

func valid(path, want string, executable bool) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || (executable && info.Mode()&0100 == 0) {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return err == nil && fmt.Sprintf("%x", h.Sum(nil)) == want
}

func (r release) verified(dir string) bool {
	return valid(filepath.Join(dir, "msb"), r.binarySHA, true) && valid(filepath.Join(dir, r.library), r.librarySHA, false)
}

func (r release) install(ctx context.Context, dir, url string, log io.Writer) error {
	if r.verified(dir) {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Reuse a verified installation from the former versioned layout offline.
	legacy := filepath.Join(filepath.Dir(dir), "msb", version+"-"+platform)
	if r.verified(legacy) {
		if err := r.publish(legacy, dir); err != nil {
			return err
		}
		// Only remove directories that are now empty.
		_ = os.Remove(legacy)
		_ = os.Remove(filepath.Dir(legacy))
		return nil
	}
	stage, err := os.MkdirTemp(dir, ".download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	fmt.Fprintf(log, "Downloading Microsandbox %s for %s into %s\n", version, platform, dir)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: %s", url, resp.Status)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || (h.Name != "msb" && h.Name != r.library) || h.Size > 128<<20 {
			return fmt.Errorf("unexpected Microsandbox archive entry %q", h.Name)
		}
		mode := os.FileMode(0600)
		if h.Name == "msb" {
			mode = 0700
		}
		f, err := os.OpenFile(filepath.Join(stage, h.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, tr)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if !r.verified(stage) {
		return fmt.Errorf("Microsandbox %s checksum mismatch or missing file", version)
	}
	return r.publish(stage, dir)
}

// Only publish complete verified files, with the executable installed last.
func (r release) publish(stage, dir string) error {
	for _, name := range []string{r.library, "msb"} {
		if err := os.Rename(filepath.Join(stage, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}
