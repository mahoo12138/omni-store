package shares

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/omni-store/omnistore/internal/db"
	"github.com/omni-store/omnistore/internal/files"
	"github.com/omni-store/omnistore/internal/locks"
	"github.com/omni-store/omnistore/internal/models"
	"github.com/omni-store/omnistore/internal/sources"
	"github.com/omni-store/omnistore/internal/users"
)

func TestPasswordShareDownloadLimitAndDirectoryBrowse(t *testing.T) {
	service, fileService, source, user, root := newShareTestService(t)
	if _, _, err := fileService.UploadWithLockTokens(source, "", "note.txt", strings.NewReader("note"), false, nil, &user.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fileService.UploadWithLockTokens(source, "docs", "guide.txt", strings.NewReader("guide"), false, nil, &user.ID); err != nil {
		t.Fatal(err)
	}

	share, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/note.txt", Password: "open-sesame", MaxDownloads: 1})
	if err != nil {
		t.Fatal(err)
	}
	info, err := service.PublicInfo(share.Key, "")
	if err != nil || !info.Protected || info.AccessGranted {
		t.Fatalf("locked info=%+v err=%v", info, err)
	}
	if _, _, err := service.Unlock(share.Key, "wrong", "127.0.0.1"); !errors.Is(err, ErrPassword) {
		t.Fatalf("wrong password error=%v", err)
	}
	token, _, err := service.Unlock(share.Key, "open-sesame", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	info, err = service.PublicInfo(share.Key, token)
	if err != nil || !info.AccessGranted {
		t.Fatalf("unlocked info=%+v err=%v", info, err)
	}
	resolved, _, relPath, err := service.Resolve(share.Key, token, "")
	if err != nil || relPath != "note.txt" {
		t.Fatalf("resolve path=%q share=%+v err=%v", relPath, resolved, err)
	}
	if err := service.ReserveDownload(share.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublicInfo(share.Key, token); !errors.Is(err, ErrExhausted) {
		t.Fatalf("exhausted share error=%v", err)
	}

	directory, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/docs"})
	if err != nil {
		t.Fatal(err)
	}
	listing, err := service.Browse(directory.Key, "", "", files.ListOptions{Page: 1, PageSize: 20})
	if err != nil || listing.Total != 1 || listing.Items[0].Name != "guide.txt" {
		t.Fatalf("directory listing=%+v err=%v", listing, err)
	}
}

func TestUnlockRejectsUnknownSharesWithoutAllocatingLimiterState(t *testing.T) {
	service, _, _, _, _ := newShareTestService(t)
	for i := 0; i < 100; i++ {
		if _, _, err := service.Unlock("shr-random-"+strconv.Itoa(i), "wrong", "198.51.100.10"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown share unlock error=%v", err)
		}
	}
	if got := len(service.limiter.byShare); got != 0 {
		t.Fatalf("unknown shares allocated %d share limiter keys", got)
	}
	if got := len(service.limiter.byIP); got != 0 {
		t.Fatalf("unknown shares allocated %d IP limiter keys", got)
	}
}

func TestUnlockLimiterBoundsShareAndIPWindowsAndSweepsState(t *testing.T) {
	now := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	limiter := newUnlockLimiter(time.Minute, 2, 3, 2)
	limiter.now = func() time.Time { return now }

	if !limiter.allow("198.51.100.1", 1) || !limiter.allow("198.51.100.1", 1) {
		t.Fatal("share attempts below threshold were rejected")
	}
	if limiter.allow("198.51.100.1", 1) {
		t.Fatal("share threshold was not enforced")
	}
	if !limiter.allow("198.51.100.1", 2) {
		t.Fatal("second share attempt was rejected before IP threshold")
	}
	if limiter.allow("198.51.100.1", 2) {
		t.Fatal("IP total threshold was not enforced across shares")
	}

	if !limiter.allow("198.51.100.2", 2) || !limiter.allow("198.51.100.3", 3) {
		t.Fatal("independent IP attempts were rejected")
	}
	if len(limiter.byIP) > 2 || len(limiter.byShare) > 2 {
		t.Fatalf("limiter exceeded key cap: IP=%d share=%d", len(limiter.byIP), len(limiter.byShare))
	}

	now = now.Add(2 * time.Minute)
	if !limiter.allow("198.51.100.4", 4) {
		t.Fatal("expired limiter window was not released")
	}
	if len(limiter.byIP) != 1 || len(limiter.byShare) != 1 {
		t.Fatalf("TTL sweep retained expired state: IP=%d share=%d", len(limiter.byIP), len(limiter.byShare))
	}
}

func TestShareFollowsMoveTrashRestoreAndPurge(t *testing.T) {
	service, fileService, source, user, _ := newShareTestService(t)
	if _, _, err := fileService.UploadWithLockTokens(source, "", "move-me.txt", strings.NewReader("data"), false, nil, &user.ID); err != nil {
		t.Fatal(err)
	}
	share, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/move-me.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fileService.MoveWithLockTokens(source, "move-me.txt", "renamed.txt", nil, &user.ID); err != nil {
		t.Fatal(err)
	}
	share, err = service.get(share.Key)
	if err != nil || share.RelativePath != "renamed.txt" {
		t.Fatalf("share after move=%+v err=%v", share, err)
	}
	trash, err := fileService.MoveToTrash(source, "renamed.txt", user.ID)
	if err != nil {
		t.Fatal(err)
	}
	share, err = service.get(share.Key)
	if err != nil || !share.InTrash {
		t.Fatalf("share after trash=%+v err=%v", share, err)
	}
	if _, err := service.PublicInfo(share.Key, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("trashed share remained public: %v", err)
	}
	if _, err := fileService.RestoreTrash(source, trash.Key, "restored.txt", user.ID); err != nil {
		t.Fatal(err)
	}
	share, err = service.get(share.Key)
	if err != nil || share.InTrash || share.RelativePath != "restored.txt" {
		t.Fatalf("share after restore=%+v err=%v", share, err)
	}
	trash, err = fileService.MoveToTrash(source, "restored.txt", user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fileService.PurgeTrash(source, trash.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := service.get(share.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("purged share error=%v", err)
	}
}

// 1.2.0：公开信息接口需要区分“不存在”“已过期”“次数用完”，
// 并在通过密码校验后返回文件大小供预览解析器使用。
func TestPublicInfoDistinguishesStatesAndExposesSize(t *testing.T) {
	service, fileService, source, user, _ := newShareTestService(t)
	if _, _, err := fileService.UploadWithLockTokens(source, "", "photo.png", strings.NewReader("hello"), false, nil, &user.ID); err != nil {
		t.Fatal(err)
	}

	fileShare, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/photo.png"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := service.PublicInfo(fileShare.Key, "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size == nil || *info.Size != int64(len("hello")) {
		t.Fatalf("file share size=%v err=%v", info.Size, err)
	}

	limited, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/photo.png", MaxDownloads: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ReserveDownload(limited.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublicInfo(limited.Key, ""); !errors.Is(err, ErrExhausted) {
		t.Fatalf("exhausted info error=%v", err)
	}

	expired, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/photo.png"})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	if _, err := service.db.Exec(`UPDATE file_shares SET expires_at = ? WHERE id = ?`, past, expired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublicInfo(expired.Key, ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired info error=%v", err)
	}

	if _, err := service.PublicInfo("shr-missing", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing share error=%v", err)
	}
}

func TestUnlockGlobalShareBruteForceLimitAcrossIPs(t *testing.T) {
	service, fileService, source, user, _ := newShareTestService(t)
	if _, _, err := fileService.UploadWithLockTokens(source, "", "secret.txt", strings.NewReader("data"), false, nil, &user.ID); err != nil {
		t.Fatal(err)
	}
	share, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/secret.txt", Password: "1234"})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	service.limiter.now = func() time.Time { return now }
	service.limiter.maxGlobalPerShare = 3

	// 合法访客连续成功解锁不应消耗全局失败次数。
	for i := 1; i <= 5; i++ {
		if _, _, err := service.Unlock(share.Key, "1234", "198.51.100."+strconv.Itoa(i)); err != nil {
			t.Fatalf("legitimate unlock %d failed: %v", i, err)
		}
	}

	// 来自 3 个不同 IP 的错误密码尝试触发单分享全局冷却。
	for i := 10; i < 13; i++ {
		if _, _, err := service.Unlock(share.Key, "0000", "203.0.113."+strconv.Itoa(i)); !errors.Is(err, ErrPassword) {
			t.Fatalf("expected ErrPassword for bad password from IP %d, got %v", i, err)
		}
	}

	// 第 4 个全新 IP 即使提交正确密码，在冷却窗口内也必须被拦截。
	if _, _, err := service.Unlock(share.Key, "1234", "203.0.113.99"); !errors.Is(err, ErrPassword) {
		t.Fatalf("expected global share cooldown to block 4th IP, got %v", err)
	}

	// 窗口过期后自动解除冷却。
	now = now.Add(unlockWindow + time.Second)
	if _, _, err := service.Unlock(share.Key, "1234", "203.0.113.99"); err != nil {
		t.Fatalf("expected unlock to recover after window expiry, got %v", err)
	}
}

func TestShareInvalidatedWhenCreatorDisabledOrPermissionRevoked(t *testing.T) {
	service, fileService, source, user, root := newShareTestService(t)
	if err := os.Mkdir(filepath.Join(root, "team"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fileService.UploadWithLockTokens(source, "team", "doc.txt", strings.NewReader("confidential"), false, nil, &user.ID); err != nil {
		t.Fatal(err)
	}
	share, err := service.Create(user, CreateInput{SourceKey: source.Key, Path: "/team", Password: "pass"})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := service.Unlock(share.Key, "pass", "198.51.100.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := service.Resolve(share.Key, token, "doc.txt"); err != nil {
		t.Fatalf("expected active share resolve to succeed: %v", err)
	}

	// 1. 管理员禁用创建者后，已有分享（即使持有效解锁 Cookie）应立即失效。
	userSvc := users.NewService(service.db)
	if err := userSvc.SetDisabled(user.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublicInfo(share.Key, token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled creator PublicInfo error=%v want ErrNotFound", err)
	}
	if _, _, err := service.Unlock(share.Key, "pass", "198.51.100.2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled creator Unlock error=%v want ErrNotFound", err)
	}
	if _, _, _, err := service.Resolve(share.Key, token, "doc.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled creator Resolve error=%v want ErrNotFound", err)
	}

	// 恢复启用后可再次访问。
	if err := userSvc.SetDisabled(user.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := service.Resolve(share.Key, token, "doc.txt"); err != nil {
		t.Fatalf("re-enabled creator Resolve failed: %v", err)
	}

	// 2. 收回创建者访问策略后，历史分享应立即失效。
	policies, err := service.sources.ListPolicies()
	if err != nil || len(policies) == 0 {
		t.Fatalf("list policies: %v len=%d", err, len(policies))
	}
	if err := service.sources.DeletePolicy(policies[0].Key); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublicInfo(share.Key, token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked policy PublicInfo error=%v want ErrNotFound", err)
	}
	if _, _, _, err := service.Resolve(share.Key, token, "doc.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked policy Resolve error=%v want ErrNotFound", err)
	}
}

func newShareTestService(t *testing.T) (*Service, *files.Service, *models.StorageSource, *models.User, string) {
	t.Helper()
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	conn, err := db.Open(filepath.Join(dataDir, "omnistore.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := users.NewService(conn).Create("share-user", "Share User", "test-password", models.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	sourceService := sources.NewService(conn, dataDir)
	root := filepath.Join(base, "source")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := sourceService.Create(sources.CreateInput{Name: "Shared files", RootPath: root, ExcludePatterns: []string{}, HasPatterns: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sourceService.CreatePolicy(sources.PolicyInput{Name: "Share editors", UserIDs: []int64{user.ID}, Sources: []sources.PolicySourceInput{{SourceKey: source.Key, Permission: models.PermissionReadWrite}}}); err != nil {
		t.Fatal(err)
	}
	fileService := files.NewService(conn, sourceService, locks.NewManager())
	return NewService(conn, sourceService, fileService, "http://example.test"), fileService, source, user, root
}
