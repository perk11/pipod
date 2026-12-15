package microsandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func testReleaseServer(t *testing.T, files map[string]string) string {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0644}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(b.Bytes()) }))
	t.Cleanup(s.Close)
	return s.URL
}

func TestInstall(t *testing.T) {
	stateDir := t.TempDir()
	dir := RuntimeDir(stateDir)
	digest := func(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }
	r := release{library: "lib", binarySHA: digest("binary"), librarySHA: digest("kernel")}
	url := testReleaseServer(t, map[string]string{"msb": "binary", "lib": "kernel"})
	if err := r.install(t.Context(), dir, url, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "bin", "msb")); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(stateDir, "msb", version+"-"+platform)
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, legacy); err != nil {
		t.Fatal(err)
	}
	if err := r.install(t.Context(), dir, "invalid offline URL", io.Discard); err != nil {
		t.Fatalf("offline migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(legacy, "msb")); !os.IsNotExist(err) {
		t.Errorf("legacy executable still present: %v", err)
	}
	if err := r.install(t.Context(), dir, "invalid offline URL", io.Discard); err != nil {
		t.Fatalf("cache hit: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lib"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, files := range []map[string]string{
		{"msb": "wrong", "lib": "kernel"},
		{"msb": "binary"},
		{"msb": "binary", "lib": "kernel", "../unexpected": "x"},
	} {
		if err := r.install(t.Context(), dir, testReleaseServer(t, files), io.Discard); err == nil {
			t.Fatalf("accepted invalid release %v", files)
		}
		if !valid(filepath.Join(dir, "msb"), r.binarySHA, true) {
			t.Fatal("bad archive replaced executable")
		}
	}
	if err := r.install(t.Context(), dir, url, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !valid(filepath.Join(dir, "lib"), r.librarySHA, false) {
		t.Fatal("failed to repair kernel library")
	}
}
