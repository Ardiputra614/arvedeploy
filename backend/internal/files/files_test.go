package files

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newRoot(t *testing.T) (*Root, string) {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, "myapp")
	if err := os.Mkdir(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	r, err := ForProject(base, "myapp")
	if err != nil {
		t.Fatal(err)
	}
	return r, dir
}

func TestCRUD(t *testing.T) {
	r, dir := newRoot(t)
	if err := r.Mkdir("uploads"); err != nil {
		t.Fatal(err)
	}
	if err := r.Write("uploads/a.txt", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	if err := r.Write("uploads/a.txt", strings.NewReader("hello again"), 11); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := r.Read("/uploads/a.txt", &buf); err != nil || buf.String() != "hello again" {
		t.Fatalf("read: %v %q", err, buf.String())
	}
	if err := os.WriteFile(filepath.Join(dir, marker), nil, 0o640); err != nil {
		t.Fatal(err)
	}
	list, err := r.List("")
	if err != nil || len(list) != 1 || list[0].Name != "uploads" || list[0].Type != "dir" {
		t.Fatalf("list root: %v %+v", err, list)
	}
	if err := r.Rename("uploads/a.txt", "b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := r.Write("uploads/c.txt", strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename("b.txt", "uploads/c.txt"); !errors.Is(err, ErrExists) {
		t.Fatalf("rename over existing: %v", err)
	}
	if err := r.Delete("uploads"); err != nil {
		t.Fatal(err)
	}
	list, _ = r.List("/")
	if len(list) != 1 || list[0].Name != "b.txt" {
		t.Fatalf("after delete: %+v", list)
	}
	if err := r.Delete(marker); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("marker must be protected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, marker)); err != nil {
		t.Fatal("marker removed")
	}
}

func TestRejectsEscapes(t *testing.T) {
	r, dir := newRoot(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The application plants symlinks to escape the data directory.
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "file-link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../x", "a/../../x", "link/secret", "./x", "a//b"} {
		if err := r.Write(p, strings.NewReader("pwned"), 5); err == nil {
			t.Fatalf("write %q succeeded", p)
		}
	}
	var buf bytes.Buffer
	if err := r.Read("file-link", &buf); err == nil || buf.Len() > 0 {
		t.Fatal("read followed a symlink")
	}
	if _, err := r.List("link"); err == nil {
		t.Fatal("list followed a symlink")
	}
	if err := r.Mkdir("link/new"); err == nil {
		t.Fatal("mkdir followed a symlink")
	}
	// Writing over a symlink name must not touch its target.
	if err := r.Write("file-link", strings.NewReader("pwned"), 5); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("write over symlink: %v", err)
	}
	// Deleting a symlinked directory removes the link only.
	if err := r.Delete("link"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "top secret" {
		t.Fatal("target changed")
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("symlink target deleted")
	}
	if _, err := ForProject(t.TempDir(), "../etc"); err == nil {
		t.Fatal("bad key accepted")
	}
	missing, _ := ForProject(t.TempDir(), "nodata")
	if _, err := missing.List(""); !errors.Is(err, ErrNoData) {
		t.Fatalf("missing dir: %v", err)
	}
}

func TestSizeLimit(t *testing.T) {
	r, dir := newRoot(t)
	big := bytes.NewReader(make([]byte, MaxFileSize+1))
	if err := r.Write("big.bin", big, -1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected too large, got %v", err)
	}
	if err := r.Write("short.txt", strings.NewReader("abc"), 10); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("expected incomplete, got %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
}
