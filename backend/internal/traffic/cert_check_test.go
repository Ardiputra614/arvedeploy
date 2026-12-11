package traffic

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckCertificate(t *testing.T) {
	root := t.TempDir()
	if err := CheckCertificate(root, "app.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected not exist, got %v", err)
	}
	dir := filepath.Join(root, "app.example.com")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"fullchain.pem", "privkey.pem"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckCertificate(root, "app.example.com"); err != nil {
		t.Fatalf("expected usable certificate, got %v", err)
	}
}

// certbot keeps live/ at 0700 root; without traverse access the service user
// gets EACCES, which must be reported instead of silently staying on HTTP.
func TestCheckCertificateReportsPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "app.example.com")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"fullchain.pem", "privkey.pem"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(root, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if err := CheckCertificate(root, "app.example.com"); !errors.Is(err, ErrCertificateUnreadable) {
		t.Fatalf("expected ErrCertificateUnreadable, got %v", err)
	}
}
