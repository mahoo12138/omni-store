// Package sources 负责存储源管理、路径安全校验和排除规则。
package sources

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/omni-store/omnistore/internal/auth"
)

// 系统敏感目录黑名单（覆盖 Linux、macOS 关键系统目录，README §10.5）。
var sensitiveDirs = []string{
	"/etc", "/boot", "/proc", "/sys", "/dev", "/run",
	"/var", "/usr", "/bin", "/sbin", "/lib", "/lib64",
	"/root", "/lost+found", "/snap",
	"/private/etc", "/private/var/root", "/private/var/db", "/private/var/run",
	"/System", "/Library", "/Applications", "/cores",
}

// Windows 常见系统敏感目录前缀（小写规范化比对）。
var windowsSensitiveDirs = []string{
	"c:/windows", "c:/program files", "c:/program files (x86)", "c:/programdata",
}

// 用户宿主敏感配置目录名（任意路径段命中即拒绝挂载）。
var sensitiveHiddenSegments = map[string]bool{
	".ssh":    true,
	".gnupg":  true,
	".aws":    true,
	".kube":   true,
	".docker": true,
}

// pathContains 判断 child 是否等于 parent 或位于 parent 之下。
// Windows 开发环境下忽略大小写。
func pathContains(parent, child string) bool {
	p := filepath.Clean(parent)
	c := filepath.Clean(child)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
		c = strings.ToLower(c)
	}
	if p == c {
		return true
	}
	return strings.HasPrefix(c, p+string(filepath.Separator))
}

func isSensitiveSystemPath(real string) (string, bool) {
	slashReal := filepath.ToSlash(real)
	for _, s := range sensitiveDirs {
		if slashReal == s || strings.HasPrefix(slashReal, s+"/") {
			return s, true
		}
	}
	if runtime.GOOS == "windows" {
		lower := strings.ToLower(slashReal)
		for _, s := range windowsSensitiveDirs {
			if lower == s || strings.HasPrefix(lower, s+"/") {
				return s, true
			}
		}
	}
	for _, seg := range strings.Split(slashReal, "/") {
		if sensitiveHiddenSegments[strings.ToLower(seg)] {
			return seg, true
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		realHome := home
		if r, err := filepath.EvalSymlinks(home); err == nil {
			realHome = r
		}
		// 禁止直接将整个用户主目录作为存储源根挂载（允许其下显式业务子目录）。
		if filepath.Clean(real) == filepath.Clean(realHome) {
			return realHome, true
		}
	}
	return "", false
}

// ValidateRootPath 执行新建存储源的全部路径安全校验（README §10.5）。
// 返回解析符号链接后的真实绝对路径。
// existingRoots 是已有存储源的 root_path 列表，用于防重叠。
func ValidateRootPath(input, dataDir string, existingRoots []string) (string, error) {
	return ValidateRootPathWithAllowed(input, dataDir, existingRoots, nil)
}

// ValidateRootPathWithAllowed 在 ValidateRootPath 基础上支持可选的允许挂载根目录白名单。
// 当 allowedRoots 非空时，目标真实路径必须位于至少一个白名单根目录下。
func ValidateRootPathWithAllowed(input, dataDir string, existingRoots, allowedRoots []string) (string, error) {
	if strings.TrimSpace(input) == "" {
		return "", fmt.Errorf("root_path 不能为空")
	}

	abs, err := filepath.Abs(input)
	if err != nil {
		return "", fmt.Errorf("解析绝对路径失败: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("路径不存在或无法解析: %s", input)
	}

	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("路径不存在: %s", input)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("路径不是目录: %s", input)
	}

	// 禁止挂载根目录。
	if real == "/" || real == filepath.VolumeName(real)+string(filepath.Separator) {
		return "", fmt.Errorf("禁止挂载根目录")
	}

	// 若配置了允许挂载根目录白名单，强制校验目标路径位于白名单根内。
	if err := checkAllowedSourceRoots(real, allowedRoots); err != nil {
		return "", err
	}

	// 禁止挂载系统敏感目录（本身或其子目录）与宿主凭据目录。
	if blocked, ok := isSensitiveSystemPath(real); ok {
		return "", fmt.Errorf("禁止挂载系统敏感目录: %s", blocked)
	}

	// 禁止与系统数据目录本身、父目录或子目录重叠（README §5.2）。
	realDataDir := dataDir
	if r, err := filepath.EvalSymlinks(dataDir); err == nil {
		realDataDir = r
	}
	if pathContains(realDataDir, real) || pathContains(real, realDataDir) {
		return "", fmt.Errorf("禁止挂载 OmniStore 系统数据目录及其父/子目录")
	}

	// 禁止与已有存储源重叠。
	for _, existing := range existingRoots {
		if pathContains(existing, real) || pathContains(real, existing) {
			return "", fmt.Errorf("与已有存储源路径重叠: %s", existing)
		}
	}

	// 读写权限预检。
	if err := writePrecheck(real); err != nil {
		return "", err
	}
	return real, nil
}

func checkAllowedSourceRoots(real string, allowedRoots []string) error {
	cleaned := make([]string, 0, len(allowedRoots))
	for _, raw := range allowedRoots {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		cleaned = append(cleaned, filepath.Clean(abs))
	}
	if len(cleaned) == 0 {
		return nil
	}
	for _, root := range cleaned {
		if pathContains(root, real) {
			return nil
		}
	}
	return fmt.Errorf("存储源路径不在允许挂载的根目录白名单内")
}

// writePrecheck 执行读写预检（README §10.5）：
// 列目录 -> 创建隐藏测试文件 -> 写 1 字节 -> 删除。
func writePrecheck(dir string) error {
	if _, err := os.ReadDir(dir); err != nil {
		return fmt.Errorf("目录不可读，请检查应用进程对该目录的读权限和挂载配置")
	}
	testFile := filepath.Join(dir, ".omnistore-write-test-"+auth.NewRandomToken("", 6))
	f, err := os.OpenFile(testFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		// Do not wrap err: the OS error contains the absolute probe path.
		return fmt.Errorf("目录不可写，请检查应用进程对该目录的写权限和挂载配置")
	}
	_, werr := f.Write([]byte{0})
	cerr := f.Close()
	rerr := os.Remove(testFile)
	if werr != nil || cerr != nil || rerr != nil {
		return fmt.Errorf("目录读写预检失败，请检查应用进程对该目录的读写权限和挂载配置")
	}
	return nil
}

var mountPathRe = regexp.MustCompile(`^/[a-z0-9_/-]+$`)

// NormalizeMountPath 校验并规范化公开挂载路径（README §12.3）。
// existing 是其他存储源已占用的挂载路径，用于唯一性和互相包含检查。
func NormalizeMountPath(input string, existing []string) (string, error) {
	p := strings.TrimRight(strings.TrimSpace(input), "/")
	if p == "" || p == "/" {
		return "", fmt.Errorf("公开挂载路径不能为空或 /")
	}
	if !mountPathRe.MatchString(p) {
		return "", fmt.Errorf("公开挂载路径必须以 / 开头，只允许小写字母、数字、短横线、下划线和 /")
	}
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if seg == "" {
			return "", fmt.Errorf("公开挂载路径不允许连续斜杠")
		}
	}
	for _, e := range existing {
		if e == p || strings.HasPrefix(e, p+"/") || strings.HasPrefix(p, e+"/") {
			return "", fmt.Errorf("公开挂载路径与已有路径 %s 冲突或互相包含", e)
		}
	}
	return p, nil
}
