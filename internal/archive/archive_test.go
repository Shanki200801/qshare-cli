package archive

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZipRoundTrip(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "a", "b"), 0o755)
	os.MkdirAll(filepath.Join(src, "empty"), 0o755)
	os.WriteFile(filepath.Join(src, "top.txt"), []byte("top"), 0o644)
	os.WriteFile(filepath.Join(src, "a", "b", "deep.txt"), []byte("deep"), 0o600)

	zp, err := ZipDir(src)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(zp)
	dst := filepath.Join(t.TempDir(), "out")
	if err := Unzip(zp, dst); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"top.txt": "top", "a/b/deep.txt": "deep"} {
		got, err := os.ReadFile(filepath.Join(dst, path))
		if err != nil || string(got) != want {
			t.Fatalf("%s: got %q, %v", path, got, err)
		}
	}
	if st, err := os.Stat(filepath.Join(dst, "empty")); err != nil || !st.IsDir() {
		t.Fatal("empty dir not preserved")
	}
}

func TestUnzipRejectsZipSlip(t *testing.T) {
	zp := filepath.Join(t.TempDir(), "evil.zip")
	f, _ := os.Create(zp)
	zw := zip.NewWriter(f)
	w, _ := zw.Create("../../escaped.txt")
	w.Write([]byte("pwned"))
	zw.Close()
	f.Close()

	dst := filepath.Join(t.TempDir(), "out")
	err := Unzip(zp, dst)
	if err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("want unsafe path error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "..", "..", "escaped.txt")); err == nil {
		t.Fatal("file escaped the destination")
	}
}
