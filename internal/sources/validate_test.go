package sources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omni-store/omnistore/internal/db"
)

func TestValidateRootPathDoesNotExposeWriteProbePath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write a read-only directory; run this regression test as a non-root user")
	}

	base := t.TempDir()
	root := filepath.Join(base, "read-only-source")
	if err := os.Mkdir(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

	_, err := ValidateRootPath(root, filepath.Join(base, "data"), nil)
	if err == nil {
		t.Fatal("expected read-only source to fail validation")
	}
	if !strings.Contains(err.Error(), "目录不可写") {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if strings.Contains(err.Error(), ".omnistore-write-test-") {
		t.Fatalf("write probe path leaked in validation error: %v", err)
	}
}

func TestValidateRootPathRejectsSensitiveHiddenSegments(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	for _, seg := range []string{".ssh", ".gnupg", ".aws", ".kube", ".docker"} {
		dir := filepath.Join(base, "user", seg)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateRootPath(dir, dataDir, nil); err == nil || !strings.Contains(err.Error(), "禁止挂载系统敏感目录") {
			t.Fatalf("expected sensitive hidden segment %s to be rejected, got %v", seg, err)
		}
	}
}

func TestValidateRootPathWithAllowedRoots(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	allowedRoot := filepath.Join(base, "allowed")
	inside := filepath.Join(allowedRoot, "media")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{inside, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	symlinkEscape := filepath.Join(allowedRoot, "escape-link")
	if err := os.Symlink(outside, symlinkEscape); err != nil {
		t.Fatal(err)
	}

	if _, err := ValidateRootPathWithAllowed(inside, dataDir, nil, []string{allowedRoot}); err != nil {
		t.Fatalf("expected path inside allowed root to pass, got %v", err)
	}
	if _, err := ValidateRootPathWithAllowed(outside, dataDir, nil, []string{allowedRoot}); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected outside path to be rejected by allowlist, got %v", err)
	}
	if _, err := ValidateRootPathWithAllowed(symlinkEscape, dataDir, nil, []string{allowedRoot}); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected symlink escaping allowlist to be rejected, got %v", err)
	}
}

func TestServiceAllowedRootsEnforcedInPreflightAndCreate(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	conn, err := db.Open(filepath.Join(dataDir, "omnistore.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	allowedRoot := filepath.Join(base, "mnt")
	allowedSub := filepath.Join(allowedRoot, "photos")
	disallowed := filepath.Join(base, "other")
	for _, dir := range []string{allowedSub, disallowed} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(conn, dataDir)
	svc.SetAllowedRoots([]string{allowedRoot})

	if _, err := svc.Preflight(PreflightInput{RootPath: disallowed}); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected preflight outside allowlist to fail, got %v", err)
	}
	if _, err := svc.Create(CreateInput{Name: "Bad", RootPath: disallowed}); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected create outside allowlist to fail, got %v", err)
	}
	if _, err := svc.Preflight(PreflightInput{RootPath: allowedSub}); err != nil {
		t.Fatalf("expected preflight inside allowlist to succeed, got %v", err)
	}
	created, err := svc.Create(CreateInput{Name: "Photos", RootPath: allowedSub})
	if err != nil {
		t.Fatalf("expected create inside allowlist to succeed, got %v", err)
	}
	if _, err := svc.UpdateRootPath(created.Key, disallowed); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected rebind outside allowlist to fail, got %v", err)
	}
}
