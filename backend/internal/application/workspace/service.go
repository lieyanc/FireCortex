package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"

	appaudit "github.com/lieyanc/FireCortex/backend/internal/application/audit"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
	"go.uber.org/zap"
)

const (
	defaultListDepth      = 1
	maxListDepth          = 10
	defaultSearchResults  = 50
	maxSearchResults      = 500
	defaultMaxUploadBytes = 50 * 1024 * 1024 // 50 MiB fallback
)

type auditWriter interface {
	Write(ctx context.Context, input appaudit.WriteInput)
}

// AuditMeta 携带用于审计与 sandboxd 关联的请求元信息（无协议标签）。
type AuditMeta struct {
	RequestID string
	IP        string
	UserAgent string
}

// Service 封装按认证用户隔离的持久化云盘工作区业务能力（零沙箱开销）。
type Service struct {
	cfg    *config.Runtime
	client portworkspace.Client
	audit  auditWriter
	logger *zap.Logger
}

// NewService 创建工作区应用服务。
func NewService(cfg *config.Runtime, client portworkspace.Client, logger *zap.Logger) *Service {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Service{
		cfg:    cfg,
		client: client,
		logger: logger,
	}
}

// SetAuditWriter 注入审计日志写入器。
func (s *Service) SetAuditWriter(writer auditWriter) {
	s.audit = writer
}

// ListEntries 列出当前用户工作区目录下的条目。
func (s *Service) ListEntries(ctx context.Context, userID uint, path string, depth int, meta AuditMeta) (*portworkspace.ListEntriesResult, error) {
	if err := s.ensureReady(userID); err != nil {
		return nil, err
	}
	normalizedPath, err := normalizeOptionalPath(path)
	if err != nil {
		return nil, err
	}
	if depth <= 0 {
		depth = defaultListDepth
	}
	if depth > maxListDepth {
		depth = maxListDepth
	}
	res, err := s.client.ListEntries(withMeta(ctx, meta), userID, normalizedPath, depth)
	if err != nil {
		return nil, mapPortError(err)
	}
	return res, nil
}

// ReadFile 读取当前用户工作区文件内容（支持 offset/limit 切片读取）。
func (s *Service) ReadFile(ctx context.Context, userID uint, path string, offset int64, limit int64, meta AuditMeta) (*portworkspace.ReadFileResult, error) {
	if err := s.ensureReady(userID); err != nil {
		return nil, err
	}
	normalizedPath, err := normalizeRequiredPath(path)
	if err != nil {
		return nil, err
	}
	if offset < 0 || limit < 0 {
		return nil, ErrInvalidInput
	}
	res, err := s.client.ReadFile(withMeta(ctx, meta), userID, normalizedPath, offset, limit)
	if err != nil {
		return nil, mapPortError(err)
	}
	return res, nil
}

// WriteFile 向当前用户工作区写入文件内容并记录审计日志。
func (s *Service) WriteFile(ctx context.Context, userID uint, path string, content []byte, createDirs bool, meta AuditMeta) (*portworkspace.WriteFileResult, error) {
	return s.writeFileWithAction(ctx, userID, path, content, createDirs, meta, "workspace.file.write")
}

// UploadFile 上传二进制文件到当前用户工作区并记录审计日志。
func (s *Service) UploadFile(ctx context.Context, userID uint, path string, content []byte, createDirs bool, meta AuditMeta) (*portworkspace.WriteFileResult, error) {
	return s.writeFileWithAction(ctx, userID, path, content, createDirs, meta, "workspace.file.upload")
}

func (s *Service) writeFileWithAction(ctx context.Context, userID uint, path string, content []byte, createDirs bool, meta AuditMeta, action string) (*portworkspace.WriteFileResult, error) {
	if err := s.ensureReady(userID); err != nil {
		return nil, err
	}
	normalizedPath, err := normalizeRequiredPath(path)
	if err != nil {
		return nil, err
	}
	maxBytes := s.maxWriteBytes()
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("%w: size %d exceeds limit %d", ErrFileTooLarge, len(content), maxBytes)
	}
	res, err := s.client.WriteFile(withMeta(ctx, meta), userID, normalizedPath, content, createDirs)
	if err != nil {
		return nil, mapPortError(err)
	}
	s.writeAudit(ctx, userID, meta, action, normalizedPath, map[string]any{
		"path":        res.Path,
		"size":        res.Size,
		"create_dirs": createDirs,
	})
	return res, nil
}

// DeleteEntry 删除当前用户工作区中的文件或目录并记录审计日志。
func (s *Service) DeleteEntry(ctx context.Context, userID uint, path string, recursive bool, meta AuditMeta) error {
	if err := s.ensureReady(userID); err != nil {
		return err
	}
	normalizedPath, err := normalizeRequiredPath(path)
	if err != nil {
		return err
	}
	if err := s.client.DeleteEntry(withMeta(ctx, meta), userID, normalizedPath, recursive); err != nil {
		return mapPortError(err)
	}
	s.writeAudit(ctx, userID, meta, "workspace.entry.delete", normalizedPath, map[string]any{
		"path":      normalizedPath,
		"recursive": recursive,
	})
	return nil
}

// MoveEntry 移动或重命名当前用户工作区中的文件或目录并记录审计日志。
func (s *Service) MoveEntry(ctx context.Context, userID uint, src string, dst string, meta AuditMeta) (*portworkspace.MoveEntryResult, error) {
	if err := s.ensureReady(userID); err != nil {
		return nil, err
	}
	normalizedSrc, err := normalizeRequiredPath(src)
	if err != nil {
		return nil, err
	}
	normalizedDst, err := normalizeRequiredPath(dst)
	if err != nil {
		return nil, err
	}
	res, err := s.client.MoveEntry(withMeta(ctx, meta), userID, normalizedSrc, normalizedDst)
	if err != nil {
		return nil, mapPortError(err)
	}
	s.writeAudit(ctx, userID, meta, "workspace.entry.move", normalizedDst, map[string]any{
		"src": res.Src,
		"dst": res.Dst,
	})
	return res, nil
}

// SearchFiles 在当前用户工作区中全文检索文本内容。
func (s *Service) SearchFiles(ctx context.Context, userID uint, query string, glob string, maxResults int, meta AuditMeta) (*portworkspace.SearchResult, error) {
	if err := s.ensureReady(userID); err != nil {
		return nil, err
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, ErrInvalidInput
	}
	if maxResults <= 0 {
		maxResults = defaultSearchResults
	}
	if maxResults > maxSearchResults {
		maxResults = maxSearchResults
	}
	res, err := s.client.SearchFiles(withMeta(ctx, meta), userID, query, strings.TrimSpace(glob), maxResults)
	if err != nil {
		return nil, mapPortError(err)
	}
	return res, nil
}

// GetQuota 查询当前用户工作区容量与 Inode 使用量。
func (s *Service) GetQuota(ctx context.Context, userID uint, meta AuditMeta) (*portworkspace.Quota, error) {
	if err := s.ensureReady(userID); err != nil {
		return nil, err
	}
	res, err := s.client.GetQuota(withMeta(ctx, meta), userID)
	if err != nil {
		return nil, mapPortError(err)
	}
	return res, nil
}

// RecordDownloadAudit 记录用户下载工作区原始文件的审计事件。
func (s *Service) RecordDownloadAudit(ctx context.Context, userID uint, path string, size int64, meta AuditMeta) {
	s.writeAudit(ctx, userID, meta, "workspace.file.download", path, map[string]any{
		"path": path,
		"size": size,
	})
}

func (s *Service) ensureReady(userID uint) error {
	if s == nil || s.cfg == nil {
		return ErrWorkspaceUnavailable
	}
	if !s.cfg.Snapshot().Capabilities().AgentWorkspace {
		return ErrWorkspaceDisabled
	}
	if s.client == nil {
		return ErrWorkspaceUnavailable
	}
	if userID == 0 {
		return ErrInvalidInput
	}
	return nil
}

func (s *Service) maxWriteBytes() int64 {
	if s != nil && s.cfg != nil {
		if limit := s.cfg.Snapshot().MaxUploadFileBytes; limit > 0 {
			return limit
		}
	}
	return defaultMaxUploadBytes
}

func (s *Service) writeAudit(ctx context.Context, userID uint, meta AuditMeta, action string, resourceID string, detail map[string]any) {
	if s.audit == nil {
		return
	}
	s.audit.Write(ctx, appaudit.WriteInput{
		RequestID:   meta.RequestID,
		ActorUserID: userID,
		Action:      action,
		Resource:    "workspace",
		ResourceID:  resourceID,
		IP:          meta.IP,
		UserAgent:   meta.UserAgent,
		Detail:      detail,
	})
}

func withMeta(ctx context.Context, meta AuditMeta) context.Context {
	if strings.TrimSpace(meta.RequestID) == "" {
		return ctx
	}
	return portworkspace.WithRequestMeta(ctx, portworkspace.RequestMeta{
		RequestID: strings.TrimSpace(meta.RequestID),
	})
}

func normalizeOptionalPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.ContainsRune(trimmed, '\x00') {
		return "", ErrInvalidPath
	}
	return trimmed, nil
}

func normalizeRequiredPath(raw string) (string, error) {
	trimmed, err := normalizeOptionalPath(raw)
	if err != nil {
		return "", err
	}
	cleaned := strings.TrimLeft(trimmed, "/")
	if cleaned == "" || cleaned == "." {
		return "", ErrInvalidPath
	}
	return trimmed, nil
}

func mapPortError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, portworkspace.ErrNotFound):
		return fmt.Errorf("%w: %v", ErrEntryNotFound, err)
	case errors.Is(err, portworkspace.ErrQuotaExceeded):
		return fmt.Errorf("%w: %v", ErrQuotaExceeded, err)
	case errors.Is(err, portworkspace.ErrForbiddenPath):
		return fmt.Errorf("%w: %v", ErrForbiddenPath, err)
	case errors.Is(err, portworkspace.ErrInvalidPath):
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	case errors.Is(err, portworkspace.ErrConflict):
		return fmt.Errorf("%w: %v", ErrConflict, err)
	case errors.Is(err, portworkspace.ErrUnavailable):
		return fmt.Errorf("%w: %v", ErrWorkspaceUnavailable, err)
	default:
		return err
	}
}
