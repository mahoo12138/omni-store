package files

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCreateArchivePreservesTreesAndFiltersHiddenContent(t *testing.T) {
	service, source, root := newQuotaTestService(t, 0)
	if err := service.sources.SetExcludePatterns(source.ID, []string{"folder/private/**"}); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"note.txt":                                   "note",
		filepath.Join("folder", "visible.txt"):       "visible",
		filepath.Join("folder", "empty", ".keep"):    "placeholder",
		filepath.Join("folder", "private", "x.txt"):  "secret",
		filepath.Join("folder", ".omnistore-copy-x"): "internal",
	} {
		absolute := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "folder", "actually-empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "escape.txt")
	if err := os.WriteFile(outside, []byte("secret-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "folder", "escape-link.txt")); err != nil {
		t.Fatal(err)
	}

	pkg, err := service.CreateArchive(source, []string{"folder", "note.txt"})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(pkg.Path)
	zr, err := zip.OpenReader(pkg.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	entries := make(map[string]bool, len(zr.File))
	for _, entry := range zr.File {
		entries[entry.Name] = true
	}
	for _, expected := range []string{"folder/", "folder/visible.txt", "folder/actually-empty/", "note.txt"} {
		if !entries[expected] {
			t.Errorf("missing archive entry %q; got %v", expected, entries)
		}
	}
	for _, hidden := range []string{"folder/private/", "folder/private/x.txt", "folder/.omnistore-copy-x", "folder/escape-link.txt"} {
		if entries[hidden] {
			t.Errorf("hidden entry leaked into archive: %q", hidden)
		}
	}
}

func TestCreateArchiveRejectsInvalidSelectionsWithoutLeavingTemporaryFiles(t *testing.T) {
	service, source, root := newQuotaTestService(t, 0)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateArchive(source, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty selection error=%v, want ErrInvalid", err)
	}
	if _, err := service.CreateArchive(source, []string{"missing.txt"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing selection error=%v, want ErrNotFound", err)
	}
	leftovers, err := filepath.Glob(filepath.Join(service.sources.DataDir(), "tmp", "omnistore-download-*.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary archives were not cleaned up: %v", leftovers)
	}
}

// 1.2.0：分享目录打包下载必须流式写出，并沿用 CreateArchive 的排除与安全过滤。
func TestPrepareStreamArchiveWritesZipWithFilters(t *testing.T) {
	service, source, root := newQuotaTestService(t, 0)
	if err := service.sources.SetExcludePatterns(source.ID, []string{"folder/private/**"}); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"top.txt":                                   "top",
		filepath.Join("folder", "visible.txt"):      "visible",
		filepath.Join("folder", "private", "x.txt"): "secret",
	} {
		absolute := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	plan, err := service.PrepareStreamArchive(source, "folder")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Filename() != "folder.zip" {
		t.Fatalf("filename=%q", plan.Filename())
	}
	var buf bytes.Buffer
	if err := plan.Write(&buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	entries := make(map[string]bool, len(zr.File))
	for _, entry := range zr.File {
		entries[entry.Name] = true
	}
	if !entries["folder/visible.txt"] || entries["folder/private/x.txt"] {
		t.Fatalf("streamed archive filter wrong: %v", entries)
	}

	// 打包目标是文件或不存在路径时应直接失败，调用方仍能返回明确错误。
	if _, err := service.PrepareStreamArchive(source, "top.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("file target error=%v, want ErrInvalid", err)
	}
	if _, err := service.PrepareStreamArchive(source, "missing-dir"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing target error=%v, want ErrNotFound", err)
	}
}

func TestArchiveEnforcesLimitsAndConcurrencySlots(t *testing.T) {
	service, source, root := newQuotaTestService(t, 0)
	for name, content := range map[string]string{
		filepath.Join("deep", "a", "b", "c", "f.txt"): "1234567890",
		filepath.Join("many", "1.txt"):                "aaa",
		filepath.Join("many", "2.txt"):                "bbb",
		filepath.Join("many", "3.txt"):                "ccc",
	} {
		abs := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 超过最大条目数
	service.SetArchiveLimits(ArchiveLimits{MaxEntries: 3, MaxBytes: 1 << 20, MaxDepth: 10}, 2, 20*time.Millisecond)
	if _, err := service.PrepareBatchStreamArchive(context.Background(), source, []string{"many"}); !errors.Is(err, ErrArchiveLimitExceeded) {
		t.Fatalf("entry limit error=%v, want ErrArchiveLimitExceeded", err)
	}

	// 2. 超过最大未压缩字节数
	service.SetArchiveLimits(ArchiveLimits{MaxEntries: 100, MaxBytes: 5, MaxDepth: 10}, 2, 20*time.Millisecond)
	if _, err := service.PrepareStreamArchive(source, "many"); !errors.Is(err, ErrArchiveLimitExceeded) {
		t.Fatalf("bytes limit error=%v, want ErrArchiveLimitExceeded", err)
	}

	// 3. 超过最大嵌套深度
	service.SetArchiveLimits(ArchiveLimits{MaxEntries: 100, MaxBytes: 1 << 20, MaxDepth: 2}, 2, 20*time.Millisecond)
	if _, err := service.PrepareStreamArchive(source, "deep"); !errors.Is(err, ErrArchiveLimitExceeded) {
		t.Fatalf("depth limit error=%v, want ErrArchiveLimitExceeded", err)
	}

	// 4. 全局并发槽位饱和与释放
	service.SetArchiveLimits(DefaultArchiveLimits(), 1, 20*time.Millisecond)
	first, err := service.PrepareBatchStreamArchive(context.Background(), source, []string{"many"})
	if err != nil {
		t.Fatalf("first plan failed: %v", err)
	}
	if _, err := service.PrepareStreamArchive(source, "many"); !errors.Is(err, ErrArchiveBusy) {
		first.Release()
		t.Fatalf("concurrent plan error=%v, want ErrArchiveBusy", err)
	}
	var buf bytes.Buffer
	if err := first.Write(&buf); err != nil {
		t.Fatalf("first write failed: %v", err)
	}
	// 释放后应可再次获取槽位，且不落盘任何临时包。
	second, err := service.PrepareStreamArchive(source, "many")
	if err != nil {
		t.Fatalf("second plan after release failed: %v", err)
	}
	second.Release()
	leftovers, _ := filepath.Glob(filepath.Join(service.sources.DataDir(), "tmp", "omnistore-download-*.zip"))
	if len(leftovers) != 0 {
		t.Fatalf("stream archive should not write temp zips, got %v", leftovers)
	}
}
