package files

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/omni-store/omnistore/internal/locks"
	"github.com/omni-store/omnistore/internal/models"
	"github.com/omni-store/omnistore/internal/security"
)

const (
	// DefaultArchiveMaxEntries 单次 ZIP 归档允许包含的最大文件/目录条目总数。
	DefaultArchiveMaxEntries = 10_000
	// DefaultArchiveMaxBytes 单次 ZIP 归档允许包含的最大未压缩总字节数（4 GiB）。
	DefaultArchiveMaxBytes = int64(4) << 30
	// DefaultArchiveMaxDepth 单次 ZIP 归档允许遍历的最大目录嵌套深度。
	DefaultArchiveMaxDepth = 32

	defaultArchiveMaxConcurrent = 4
	defaultArchiveWaitTimeout   = 2 * time.Second
)

// ArchiveLimits 定义单次 ZIP 打包的资源硬上限，防止大目录或深嵌套树导致磁盘/CPU 耗尽。
type ArchiveLimits struct {
	MaxEntries int
	MaxBytes   int64
	MaxDepth   int
}

// DefaultArchiveLimits 返回默认归档资源限制。
func DefaultArchiveLimits() ArchiveLimits {
	return ArchiveLimits{
		MaxEntries: DefaultArchiveMaxEntries,
		MaxBytes:   DefaultArchiveMaxBytes,
		MaxDepth:   DefaultArchiveMaxDepth,
	}
}

// SetArchiveLimits 覆盖归档资源上限与全局并发槽位配置（可供运维调优或测试注入）。
func (s *Service) SetArchiveLimits(limits ArchiveLimits, maxConcurrent int, waitTimeout time.Duration) {
	s.archiveMu.Lock()
	defer s.archiveMu.Unlock()
	s.archiveLimits = limits
	if maxConcurrent > 0 {
		s.archiveSlot = make(chan struct{}, maxConcurrent)
	}
	if waitTimeout >= 0 {
		s.archiveWait = waitTimeout
	}
}

func (s *Service) archiveConfig() (ArchiveLimits, chan struct{}, time.Duration) {
	s.archiveMu.RLock()
	limits := s.archiveLimits
	slot := s.archiveSlot
	wait := s.archiveWait
	s.archiveMu.RUnlock()

	if limits.MaxEntries == 0 && limits.MaxBytes == 0 && limits.MaxDepth == 0 {
		limits = DefaultArchiveLimits()
	}
	if slot == nil {
		s.archiveMu.Lock()
		if s.archiveSlot == nil {
			s.archiveSlot = make(chan struct{}, defaultArchiveMaxConcurrent)
		}
		slot = s.archiveSlot
		if s.archiveWait == 0 {
			s.archiveWait = defaultArchiveWaitTimeout
		}
		wait = s.archiveWait
		s.archiveMu.Unlock()
	}
	return limits, slot, wait
}

func (s *Service) acquireArchiveSlot(ctx context.Context) (func(), ArchiveLimits, error) {
	limits, slot, wait := s.archiveConfig()
	release := func() { <-slot }
	select {
	case slot <- struct{}{}:
		return release, limits, nil
	default:
	}
	if wait <= 0 {
		return nil, limits, ErrArchiveBusy
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case slot <- struct{}{}:
		return release, limits, nil
	case <-ctx.Done():
		return nil, limits, ErrArchiveBusy
	case <-timer.C:
		return nil, limits, ErrArchiveBusy
	}
}

type archiveBudget struct {
	limits  ArchiveLimits
	entries int
	bytes   int64
}

func newArchiveBudget(limits ArchiveLimits) *archiveBudget {
	return &archiveBudget{limits: limits}
}

func (b *archiveBudget) checkDepth(depth int) error {
	if b.limits.MaxDepth > 0 && depth > b.limits.MaxDepth {
		return fmt.Errorf("%w: 目录嵌套超过最大深度 %d", ErrArchiveLimitExceeded, b.limits.MaxDepth)
	}
	return nil
}

func (b *archiveBudget) addEntry() error {
	b.entries++
	if b.limits.MaxEntries > 0 && b.entries > b.limits.MaxEntries {
		return fmt.Errorf("%w: 条目数超过上限 %d", ErrArchiveLimitExceeded, b.limits.MaxEntries)
	}
	return nil
}

func (b *archiveBudget) addBytes(n int64) error {
	if n < 0 {
		return nil
	}
	b.bytes += n
	if b.limits.MaxBytes > 0 && b.bytes > b.limits.MaxBytes {
		return fmt.Errorf("%w: 未压缩总大小超过上限", ErrArchiveLimitExceeded)
	}
	return nil
}

func (b *archiveBudget) remainingBytes() int64 {
	if b.limits.MaxBytes <= 0 {
		return -1
	}
	rem := b.limits.MaxBytes - b.bytes
	if rem < 0 {
		return 0
	}
	return rem
}

type archiveStreamRoot struct {
	rel  string
	name string
}

// ArchivePackage 是待发送并在响应结束后清理的临时下载包。
type ArchivePackage struct {
	Path     string
	Filename string
	Size     int64
}

func (s *Service) resolveBatchArchiveRoots(src *models.StorageSource, relInputs []string) ([]archiveStreamRoot, []string, error) {
	if len(relInputs) == 0 || len(relInputs) > 100 {
		return nil, nil, fmt.Errorf("%w: 请选择 1 到 100 个条目", ErrInvalid)
	}
	roots := make([]archiveStreamRoot, 0, len(relInputs))
	seenPaths := make(map[string]struct{}, len(relInputs))
	seenNames := make(map[string]struct{}, len(relInputs))
	lockKeys := make([]string, 0, len(relInputs))
	for _, input := range relInputs {
		rel, _, err := s.prepare(src, input)
		if err != nil {
			return nil, nil, err
		}
		if rel == "" {
			return nil, nil, fmt.Errorf("%w: 不能打包存储源根目录", ErrInvalid)
		}
		if _, exists := seenPaths[rel]; exists {
			continue
		}
		name := path.Base(rel)
		if _, exists := seenNames[name]; exists {
			return nil, nil, fmt.Errorf("%w: 选中条目存在同名项 %s", ErrInvalid, name)
		}
		seenPaths[rel] = struct{}{}
		seenNames[name] = struct{}{}
		roots = append(roots, archiveStreamRoot{rel: rel, name: name})
		lockKeys = append(lockKeys, locks.Key(src.Key, rel))
	}
	if len(roots) == 0 {
		return nil, nil, fmt.Errorf("%w: 未选择有效条目", ErrInvalid)
	}
	// 固定顺序既保证归档可预测，也避免多路径锁顺序随请求变化。
	sort.Slice(roots, func(i, j int) bool { return roots[i].rel < roots[j].rel })
	return roots, lockKeys, nil
}

// CreateArchive 将同一存储源中的文件和目录打包为本地临时 ZIP。
// 调用方负责在使用完成后删除返回的临时文件；HTTP 接口应优先使用 PrepareBatchStreamArchive 流式输出。
func (s *Service) CreateArchive(src *models.StorageSource, relInputs []string) (*ArchivePackage, error) {
	roots, lockKeys, err := s.resolveBatchArchiveRoots(src, relInputs)
	if err != nil {
		return nil, err
	}
	srcRoot, err := s.sources.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	releaseSlot, limits, err := s.acquireArchiveSlot(context.Background())
	if err != nil {
		return nil, err
	}
	defer releaseSlot()

	unlock := s.locks.RLockMany(lockKeys...)
	defer unlock()

	matcher, err := s.sources.Matcher(src.ID)
	if err != nil {
		return nil, err
	}

	// 落盘前先在 *os.Root 内预检文件存在性、数量、体积与嵌套深度，避免超限任务写临时文件。
	preflight := newArchiveBudget(limits)
	for _, root := range roots {
		if err := scanArchiveRoot(srcRoot, root.rel, matcher, preflight); err != nil {
			return nil, err
		}
	}

	tmpDir := filepath.Join(s.sources.DataDir(), "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建临时目录失败: %w", err)
	}
	output, err := os.CreateTemp(tmpDir, "omnistore-download-*.zip")
	if err != nil {
		return nil, fmt.Errorf("创建下载包失败: %w", err)
	}
	outputPath := output.Name()
	cleanup := true
	defer func() {
		_ = output.Close()
		if cleanup {
			_ = os.Remove(outputPath)
		}
	}()

	zw := zip.NewWriter(output)
	budget := newArchiveBudget(limits)
	for _, root := range roots {
		if err := addArchiveRoot(zw, srcRoot, root.rel, root.name, matcher, budget); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("完成下载包失败: %w", err)
	}
	if err := output.Close(); err != nil {
		return nil, fmt.Errorf("保存下载包失败: %w", err)
	}
	info, err := os.Stat(outputPath)
	if err != nil {
		return nil, err
	}
	cleanup = false
	return &ArchivePackage{
		Path: outputPath, Filename: "omnistore-download-" + time.Now().UTC().Format("20060102T150405Z") + ".zip", Size: info.Size(),
	}, nil
}

func scanArchiveRoot(srcRoot *security.SourceRoot, relativeRoot string, matcher *security.ExcludeMatcher, budget *archiveBudget) error {
	info, err := srcRoot.Lstat(relativeRoot)
	if err != nil {
		return mapRootFSError(err)
	}
	if info.IsDir() {
		return scanArchiveDir(srcRoot, relativeRoot, matcher, budget, 0)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if err := budget.addEntry(); err != nil {
		return err
	}
	return budget.addBytes(info.Size())
}

func scanArchiveDir(srcRoot *security.SourceRoot, dirRel string, matcher *security.ExcludeMatcher, budget *archiveBudget, depth int) error {
	if err := budget.checkDepth(depth); err != nil {
		return err
	}
	if err := budget.addEntry(); err != nil {
		return err
	}
	entries, err := srcRoot.ReadDir(dirRel)
	if err != nil {
		return mapRootFSError(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		childRel := name
		if dirRel != "" {
			childRel = path.Join(dirRel, name)
		}
		if matcher.Match(childRel) || security.IsManagedNamespaceName(name) || security.IsReservedName(name) {
			continue
		}
		modeType := entry.Type()
		if modeType&os.ModeSymlink != 0 {
			continue
		}
		if modeType.IsDir() {
			if err := scanArchiveDir(srcRoot, childRel, matcher, budget, depth+1); err != nil {
				return err
			}
			continue
		}
		if modeType.IsRegular() {
			info, lerr := srcRoot.Lstat(childRel)
			if lerr != nil {
				return mapRootFSError(lerr)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if err := budget.addEntry(); err != nil {
				return err
			}
			if err := budget.addBytes(info.Size()); err != nil {
				return err
			}
		}
	}
	return nil
}

// addArchiveRoot 严格在 *os.Root (security.SourceRoot) 内递归打包目录或普通文件，
// 消除传统 filepath.WalkDir + os.Open 之间的软链接 TOCTOU 竞态，并实时施加预算约束。
func addArchiveRoot(zw *zip.Writer, srcRoot *security.SourceRoot, relativeRoot, rootName string, matcher *security.ExcludeMatcher, budget *archiveBudget) error {
	info, err := srcRoot.Lstat(relativeRoot)
	if err != nil {
		return mapRootFSError(err)
	}
	if info.IsDir() {
		return walkArchiveDir(zw, srcRoot, relativeRoot, rootName, info, matcher, budget, 0)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return addArchiveFile(zw, srcRoot, relativeRoot, rootName, budget)
}

func walkArchiveDir(zw *zip.Writer, srcRoot *security.SourceRoot, dirRel, archiveDir string, dirInfo os.FileInfo, matcher *security.ExcludeMatcher, budget *archiveBudget, depth int) error {
	if err := budget.checkDepth(depth); err != nil {
		return err
	}
	if err := budget.addEntry(); err != nil {
		return err
	}
	// 先通过 O_NOFOLLOW + *os.Root 读取目录项，确保目录在写出 ZIP 头前未被替换为软链接。
	entries, err := srcRoot.ReadDir(dirRel)
	if err != nil {
		return mapRootFSError(err)
	}
	header, err := zip.FileInfoHeader(dirInfo)
	if err != nil {
		return err
	}
	header.Name = archiveDir + "/"
	header.Method = zip.Store
	if _, err := zw.CreateHeader(header); err != nil {
		return err
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		childRel := name
		if dirRel != "" {
			childRel = path.Join(dirRel, name)
		}
		// 打包是只读输出，托管命名空间、保留名称与排除路径整体跳过，不拒绝整个归档。
		if matcher.Match(childRel) || security.IsManagedNamespaceName(name) || security.IsReservedName(name) {
			continue
		}
		modeType := entry.Type()
		if modeType&os.ModeSymlink != 0 {
			continue
		}
		childArchive := path.Join(archiveDir, name)
		if modeType.IsDir() {
			childInfo, lerr := srcRoot.Lstat(childRel)
			if lerr != nil {
				return mapRootFSError(lerr)
			}
			if err := walkArchiveDir(zw, srcRoot, childRel, childArchive, childInfo, matcher, budget, depth+1); err != nil {
				return err
			}
			continue
		}
		if modeType.IsRegular() {
			if err := addArchiveFile(zw, srcRoot, childRel, childArchive, budget); err != nil {
				return err
			}
		}
	}
	return nil
}

func addArchiveFile(zw *zip.Writer, srcRoot *security.SourceRoot, relPath, archiveName string, budget *archiveBudget) error {
	if err := budget.addEntry(); err != nil {
		return err
	}
	file, info, err := srcRoot.OpenNoFollow(relPath)
	if err != nil {
		return mapRootFSError(err)
	}
	defer file.Close()
	if !info.Mode().IsRegular() {
		return nil
	}
	remaining := budget.remainingBytes()
	if remaining >= 0 && info.Size() > remaining {
		return fmt.Errorf("%w: 未压缩总大小超过上限", ErrArchiveLimitExceeded)
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = archiveName
	header.Method = zip.Deflate
	writer, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	var src io.Reader = file
	if remaining >= 0 {
		src = io.LimitReader(file, remaining+1)
	}
	written, err := io.Copy(writer, src)
	if err != nil {
		return err
	}
	if remaining >= 0 && written > remaining {
		return fmt.Errorf("%w: 未压缩总大小超过上限", ErrArchiveLimitExceeded)
	}
	return budget.addBytes(written)
}

// StreamArchivePlan 是一次流式打包的准备结果：目标已校验、体积/条数/深度已预检、
// 全局并发槽位与子树读锁已持有。Write 直接把 ZIP 写入目标 Writer，不在磁盘生成中间文件。
type StreamArchivePlan struct {
	releaseOnce sync.Once
	unlock      func()
	releaseSlot func()
	srcRoot     *security.SourceRoot
	roots       []archiveStreamRoot
	filename    string
	matcher     *security.ExcludeMatcher
	limits      ArchiveLimits
}

// PrepareStreamArchive 校验打包目标为目录并锁定该子树。
// relRoot 为空表示打包整个存储源；调用方在放弃计划时应调用 Release。
func (s *Service) PrepareStreamArchive(src *models.StorageSource, relRoot string) (*StreamArchivePlan, error) {
	return s.PrepareStreamArchiveContext(context.Background(), src, relRoot)
}

// PrepareStreamArchiveContext 支持上下文取消的流式单目录打包准备（含并发槽位与规模预检）。
func (s *Service) PrepareStreamArchiveContext(ctx context.Context, src *models.StorageSource, relRoot string) (*StreamArchivePlan, error) {
	rel, _, err := s.prepare(src, relRoot)
	if err != nil {
		return nil, err
	}
	entry, err := s.Stat(src, rel)
	if err != nil {
		return nil, err
	}
	if entry.Type != TypeDir {
		return nil, fmt.Errorf("%w: 打包目标必须是目录", ErrInvalid)
	}
	srcRoot, err := s.sources.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	matcher, err := s.sources.Matcher(src.ID)
	if err != nil {
		return nil, err
	}
	releaseSlot, limits, err := s.acquireArchiveSlot(ctx)
	if err != nil {
		return nil, err
	}
	unlock := s.locks.RLock(locks.Key(src.Key, rel))

	if err := scanArchiveRoot(srcRoot, rel, matcher, newArchiveBudget(limits)); err != nil {
		unlock()
		releaseSlot()
		return nil, err
	}

	rootName := path.Base(rel)
	if rel == "" {
		rootName = src.Name
	}
	return &StreamArchivePlan{
		unlock:      unlock,
		releaseSlot: releaseSlot,
		srcRoot:     srcRoot,
		roots:       []archiveStreamRoot{{rel: rel, name: rootName}},
		filename:    rootName + ".zip",
		matcher:     matcher,
		limits:      limits,
	}, nil
}

// PrepareBatchStreamArchive 为私有网盘批量下载准备流式 ZIP 计划，避免在 data.dir/tmp 落盘大临时包。
func (s *Service) PrepareBatchStreamArchive(ctx context.Context, src *models.StorageSource, relInputs []string) (*StreamArchivePlan, error) {
	roots, lockKeys, err := s.resolveBatchArchiveRoots(src, relInputs)
	if err != nil {
		return nil, err
	}
	srcRoot, err := s.sources.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	matcher, err := s.sources.Matcher(src.ID)
	if err != nil {
		return nil, err
	}
	releaseSlot, limits, err := s.acquireArchiveSlot(ctx)
	if err != nil {
		return nil, err
	}
	unlock := s.locks.RLockMany(lockKeys...)

	preflight := newArchiveBudget(limits)
	for _, root := range roots {
		if err := scanArchiveRoot(srcRoot, root.rel, matcher, preflight); err != nil {
			unlock()
			releaseSlot()
			return nil, err
		}
	}

	return &StreamArchivePlan{
		unlock:      unlock,
		releaseSlot: releaseSlot,
		srcRoot:     srcRoot,
		roots:       roots,
		filename:    "omnistore-download-" + time.Now().UTC().Format("20060102T150405Z") + ".zip",
		matcher:     matcher,
		limits:      limits,
	}, nil
}

// Release 释放计划持有的读锁与全局并发槽位；与 Write 重复调用是安全的。
func (p *StreamArchivePlan) Release() {
	p.releaseOnce.Do(func() {
		if p.unlock != nil {
			p.unlock()
		}
		if p.releaseSlot != nil {
			p.releaseSlot()
		}
	})
}

// Filename 返回响应使用的下载文件名（不含路径部分）。
func (p *StreamArchivePlan) Filename() string { return p.filename }

// Write 流式写出 ZIP。遍历继续受 exclude 规则、reserved namespace、symlink 安全规则
// 与体积/条数/深度硬上限约束；开始写出后的错误无法再改变 HTTP 状态。
func (p *StreamArchivePlan) Write(w io.Writer) error {
	defer p.Release()
	zw := zip.NewWriter(w)
	budget := newArchiveBudget(p.limits)
	for _, root := range p.roots {
		if err := addArchiveRoot(zw, p.srcRoot, root.rel, root.name, p.matcher, budget); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}
