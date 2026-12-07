package files

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"time"

	"github.com/omni-store/omnistore/internal/locks"
	"github.com/omni-store/omnistore/internal/models"
	"github.com/omni-store/omnistore/internal/security"
)

// ArchivePackage 是待发送并在响应结束后清理的临时下载包。
type ArchivePackage struct {
	Path     string
	Filename string
	Size     int64
}

// CreateArchive 将同一存储源中的文件和目录打包为 ZIP。
// 调用方负责在使用完成后删除返回的临时文件。
func (s *Service) CreateArchive(src *models.StorageSource, relInputs []string) (*ArchivePackage, error) {
	if len(relInputs) == 0 || len(relInputs) > 100 {
		return nil, fmt.Errorf("%w: 请选择 1 到 100 个条目", ErrInvalid)
	}

	type archiveRoot struct {
		rel string
	}
	roots := make([]archiveRoot, 0, len(relInputs))
	seenPaths := make(map[string]struct{}, len(relInputs))
	seenNames := make(map[string]struct{}, len(relInputs))
	lockKeys := make([]string, 0, len(relInputs))
	for _, input := range relInputs {
		rel, _, err := s.prepare(src, input)
		if err != nil {
			return nil, err
		}
		if rel == "" {
			return nil, fmt.Errorf("%w: 不能打包存储源根目录", ErrInvalid)
		}
		if _, exists := seenPaths[rel]; exists {
			continue
		}
		name := path.Base(rel)
		if _, exists := seenNames[name]; exists {
			return nil, fmt.Errorf("%w: 选中条目存在同名项 %s", ErrInvalid, name)
		}
		seenPaths[rel] = struct{}{}
		seenNames[name] = struct{}{}
		roots = append(roots, archiveRoot{rel: rel})
		lockKeys = append(lockKeys, locks.Key(src.Key, rel))
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("%w: 未选择有效条目", ErrInvalid)
	}

	srcRoot, err := s.sources.OpenRoot(src)
	if err != nil {
		return nil, err
	}

	// 固定顺序既保证归档可预测，也避免多路径锁顺序随请求变化。
	sort.Slice(roots, func(i, j int) bool { return roots[i].rel < roots[j].rel })
	unlock := s.locks.RLockMany(lockKeys...)
	defer unlock()

	matcher, err := s.sources.Matcher(src.ID)
	if err != nil {
		return nil, err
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
	for _, root := range roots {
		if err := addArchiveRoot(zw, srcRoot, root.rel, path.Base(root.rel), matcher); err != nil {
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

// addArchiveRoot 严格在 *os.Root (security.SourceRoot) 内递归打包目录或普通文件，
// 消除传统 filepath.WalkDir + os.Open 之间的软链接 TOCTOU 竞态。
func addArchiveRoot(zw *zip.Writer, srcRoot *security.SourceRoot, relativeRoot, rootName string, matcher *security.ExcludeMatcher) error {
	info, err := srcRoot.Lstat(relativeRoot)
	if err != nil {
		return mapRootFSError(err)
	}
	if info.IsDir() {
		return walkArchiveDir(zw, srcRoot, relativeRoot, rootName, info, matcher)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return addArchiveFile(zw, srcRoot, relativeRoot, rootName)
}

func walkArchiveDir(zw *zip.Writer, srcRoot *security.SourceRoot, dirRel, archiveDir string, dirInfo os.FileInfo, matcher *security.ExcludeMatcher) error {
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
			if err := walkArchiveDir(zw, srcRoot, childRel, childArchive, childInfo, matcher); err != nil {
				return err
			}
			continue
		}
		if modeType.IsRegular() {
			if err := addArchiveFile(zw, srcRoot, childRel, childArchive); err != nil {
				return err
			}
		}
	}
	return nil
}

func addArchiveFile(zw *zip.Writer, srcRoot *security.SourceRoot, relPath, archiveName string) error {
	file, info, err := srcRoot.OpenNoFollow(relPath)
	if err != nil {
		return mapRootFSError(err)
	}
	defer file.Close()
	if !info.Mode().IsRegular() {
		return nil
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
	_, err = io.Copy(writer, file)
	return err
}

// StreamArchivePlan 是一次流式目录打包的准备结果：目标已校验、排除规则已加载、
// 子树读锁已持有。Write 直接把 ZIP 写入目标 Writer，不在磁盘生成中间文件。
type StreamArchivePlan struct {
	unlock       func()
	srcRoot      *security.SourceRoot
	relativeRoot string
	rootName     string
	matcher      *security.ExcludeMatcher
}

// PrepareStreamArchive 校验打包目标为目录并锁定该子树。
// relRoot 为空表示打包整个存储源；调用方在放弃计划时应调用 Release。
func (s *Service) PrepareStreamArchive(src *models.StorageSource, relRoot string) (*StreamArchivePlan, error) {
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
	rootName := path.Base(rel)
	if rel == "" {
		rootName = src.Name
	}
	return &StreamArchivePlan{
		unlock:       s.locks.RLock(locks.Key(src.Key, rel)),
		srcRoot:      srcRoot,
		relativeRoot: rel,
		rootName:     rootName,
		matcher:      matcher,
	}, nil
}

// Release 释放计划持有的读锁；与 Write 重复调用是安全的。
func (p *StreamArchivePlan) Release() { p.unlock() }

// Filename 返回响应使用的下载文件名（不含路径部分）。
func (p *StreamArchivePlan) Filename() string { return p.rootName + ".zip" }

// Write 流式写出 ZIP。遍历继续受 exclude 规则、reserved namespace 和
// symlink 安全规则约束；开始写出后的错误无法再改变 HTTP 状态。
func (p *StreamArchivePlan) Write(w io.Writer) error {
	defer p.unlock()
	zw := zip.NewWriter(w)
	if err := addArchiveRoot(zw, p.srcRoot, p.relativeRoot, p.rootName, p.matcher); err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}
