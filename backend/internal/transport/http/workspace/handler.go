package workspace

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	appworkspace "github.com/lieyanc/FireCortex/backend/internal/application/workspace"
	"github.com/lieyanc/FireCortex/backend/internal/shared/response"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
)

const maxMultipartReadBytes = 64 * 1024 * 1024 // 64 MiB defensive cap

// Handler 处理用户持久化云盘工作区 HTTP 请求。
type Handler struct {
	service *appworkspace.Service
}

// NewHandler 创建工作区 HTTP 处理器。
func NewHandler(service *appworkspace.Service) *Handler {
	return &Handler{service: service}
}

func auditMetaFromContext(c *gin.Context) appworkspace.AuditMeta {
	return appworkspace.AuditMeta{
		RequestID: middleware.MustRequestID(c),
		IP:        c.ClientIP(),
		UserAgent: c.Request.UserAgent(),
	}
}

// ListEntries godoc
// @Summary 列出工作区目录条目
// @Description 按当前登录用户隔离列出云盘工作区目录树（零沙箱开销）
// @Tags workspace
// @Produce json
// @Security BearerAuth
// @Param path query string false "相对目录路径（默认根目录）"
// @Param depth query int false "遍历深度（默认 1，最大 10）"
// @Success 200 {object} WorkspaceListEntriesResponseDoc
// @Router /workspace/entries [get]
func (h *Handler) ListEntries(c *gin.Context) {
	depth := 0
	if rawDepth := strings.TrimSpace(c.Query("depth")); rawDepth != "" {
		parsed, err := strconv.Atoi(rawDepth)
		if err != nil || parsed < 0 {
			response.InvalidQueryParam(c, "depth")
			return
		}
		depth = parsed
	}
	res, err := h.service.ListEntries(
		c.Request.Context(),
		middleware.MustUserID(c),
		c.Query("path"),
		depth,
		auditMetaFromContext(c),
	)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, toListEntriesResponse(res))
}

// ReadFile godoc
// @Summary 读取或下载工作区文件
// @Description 读取文件内容（JSON 含文本/base64），或携带 download=1 直接流式下载原始二进制文件
// @Tags workspace
// @Produce json
// @Produce octet-stream
// @Security BearerAuth
// @Param path query string true "工作区文件相对路径"
// @Param offset query int false "起始字节偏移量"
// @Param limit query int false "最大读取字节数"
// @Param download query int false "设为 1 或 true 时直接返回原始文件下载响应"
// @Success 200 {object} WorkspaceReadFileResponseDoc
// @Router /workspace/file [get]
func (h *Handler) ReadFile(c *gin.Context) {
	filePath := strings.TrimSpace(c.Query("path"))
	if filePath == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errPathRequired)
		return
	}
	var offset int64
	if rawOffset := strings.TrimSpace(c.Query("offset")); rawOffset != "" {
		parsed, err := strconv.ParseInt(rawOffset, 10, 64)
		if err != nil || parsed < 0 {
			response.InvalidQueryParam(c, "offset")
			return
		}
		offset = parsed
	}
	var limit int64
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsed, err := strconv.ParseInt(rawLimit, 10, 64)
		if err != nil || parsed < 0 {
			response.InvalidQueryParam(c, "limit")
			return
		}
		limit = parsed
	}

	userID := middleware.MustUserID(c)
	meta := auditMetaFromContext(c)
	res, err := h.service.ReadFile(c.Request.Context(), userID, filePath, offset, limit, meta)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}

	rawDownload := strings.TrimSpace(c.Query("download"))
	if rawDownload == "1" || strings.EqualFold(rawDownload, "true") {
		h.service.RecordDownloadAudit(c.Request.Context(), userID, res.Path, int64(len(res.Content)), meta)
		contentType := strings.TrimSpace(res.MimeType)
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		fileName := path.Base(strings.ReplaceAll(res.Path, "\\", "/"))
		if fileName == "" || fileName == "." || fileName == "/" {
			fileName = "download"
		}
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName}))
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, contentType, res.Content)
		return
	}

	response.Success(c, toReadFileResponse(res))
}

// WriteFile godoc
// @Summary 写入工作区文件
// @Description 通过 JSON 写入 UTF-8 文本（content）或二进制 base64（contentBase64）到用户工作区
// @Tags workspace
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body WorkspaceWriteFileRequest true "写入参数"
// @Success 200 {object} WorkspaceWriteFileResponseDoc
// @Router /workspace/file [put]
func (h *Handler) WriteFile(c *gin.Context) {
	var req WorkspaceWriteFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.InvalidRequestBody(c, err)
		return
	}
	var content []byte
	if req.ContentBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(req.ContentBase64)
		if err != nil {
			response.ErrorFrom(c, http.StatusBadRequest, errInvalidBase64Content)
			return
		}
		content = decoded
	} else {
		content = []byte(req.Content)
	}
	createDirs := true
	if req.CreateDirs != nil {
		createDirs = *req.CreateDirs
	}
	res, err := h.service.WriteFile(
		c.Request.Context(),
		middleware.MustUserID(c),
		req.Path,
		content,
		createDirs,
		auditMetaFromContext(c),
	)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, toWriteFileResponse(res))
}

// UploadFile godoc
// @Summary 上传文件到工作区
// @Description 使用 multipart/form-data 上传单个文件到目标工作区路径
// @Tags workspace
// @Accept multipart/form-data
// @Produce json
// @Security BearerAuth
// @Param file formData file true "上传的文件"
// @Param path formData string false "目标文件或目录路径（默认根目录 + 原文件名）"
// @Param createDirs formData bool false "是否自动创建父目录（默认 true）"
// @Success 200 {object} WorkspaceWriteFileResponseDoc
// @Router /workspace/upload [post]
func (h *Handler) UploadFile(c *gin.Context) {
	fileHeader, err := c.FormFile("file")
	if err != nil || fileHeader == nil {
		response.ErrorFrom(c, http.StatusBadRequest, errFileRequired)
		return
	}
	targetPath := strings.TrimSpace(c.PostForm("path"))
	if targetPath == "" {
		targetPath = fileHeader.Filename
	} else if strings.HasSuffix(targetPath, "/") {
		targetPath = targetPath + fileHeader.Filename
	}
	createDirs := true
	if rawCreateDirs := strings.TrimSpace(c.PostForm("createDirs")); rawCreateDirs != "" {
		if parsed, parseErr := strconv.ParseBool(rawCreateDirs); parseErr == nil {
			createDirs = parsed
		}
	}

	src, err := fileHeader.Open()
	if err != nil {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidFileUpload)
		return
	}
	defer src.Close()

	data, err := io.ReadAll(io.LimitReader(src, maxMultipartReadBytes+1))
	if err != nil {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidFileUpload)
		return
	}
	if int64(len(data)) > maxMultipartReadBytes {
		handleWorkspaceError(c, fmt.Errorf("%w: upload exceeds %d bytes", appworkspace.ErrFileTooLarge, maxMultipartReadBytes))
		return
	}

	res, err := h.service.UploadFile(
		c.Request.Context(),
		middleware.MustUserID(c),
		targetPath,
		data,
		createDirs,
		auditMetaFromContext(c),
	)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, toWriteFileResponse(res))
}

// DeleteEntry godoc
// @Summary 删除工作区文件或目录
// @Tags workspace
// @Produce json
// @Security BearerAuth
// @Param path query string true "待删除的工作区路径"
// @Param recursive query bool false "是否递归删除非空目录"
// @Success 200 {object} WorkspaceDeleteEntryResponseDoc
// @Router /workspace/entry [delete]
func (h *Handler) DeleteEntry(c *gin.Context) {
	entryPath := strings.TrimSpace(c.Query("path"))
	if entryPath == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errPathRequired)
		return
	}
	recursive := false
	if rawRecursive := strings.TrimSpace(c.Query("recursive")); rawRecursive != "" {
		parsed, err := strconv.ParseBool(rawRecursive)
		if err != nil {
			response.InvalidQueryParam(c, "recursive")
			return
		}
		recursive = parsed
	}
	if err := h.service.DeleteEntry(
		c.Request.Context(),
		middleware.MustUserID(c),
		entryPath,
		recursive,
		auditMetaFromContext(c),
	); err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, WorkspaceDeleteEntryResponse{Deleted: true})
}

// MoveEntry godoc
// @Summary 移动或重命名工作区文件或目录
// @Tags workspace
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body WorkspaceMoveEntryRequest true "源路径与目标路径"
// @Success 200 {object} WorkspaceMoveEntryResponseDoc
// @Router /workspace/move [post]
func (h *Handler) MoveEntry(c *gin.Context) {
	var req WorkspaceMoveEntryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.InvalidRequestBody(c, err)
		return
	}
	res, err := h.service.MoveEntry(
		c.Request.Context(),
		middleware.MustUserID(c),
		req.Src,
		req.Dst,
		auditMetaFromContext(c),
	)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, WorkspaceMoveEntryResponse{
		Src: res.Src,
		Dst: res.Dst,
	})
}

// SearchFiles godoc
// @Summary 在工作区中全文搜索文件
// @Tags workspace
// @Produce json
// @Security BearerAuth
// @Param query query string true "搜索关键词"
// @Param glob query string false "文件名通配符（如 *.py）"
// @Param maxResults query int false "最大命中条数（默认 50，最大 500）"
// @Success 200 {object} WorkspaceSearchResponseDoc
// @Router /workspace/search [get]
func (h *Handler) SearchFiles(c *gin.Context) {
	queryText := strings.TrimSpace(c.Query("query"))
	if queryText == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errQueryRequired)
		return
	}
	maxResults := 0
	if rawMax := strings.TrimSpace(c.Query("maxResults")); rawMax != "" {
		parsed, err := strconv.Atoi(rawMax)
		if err != nil || parsed < 0 {
			response.InvalidQueryParam(c, "maxResults")
			return
		}
		maxResults = parsed
	}
	res, err := h.service.SearchFiles(
		c.Request.Context(),
		middleware.MustUserID(c),
		queryText,
		c.Query("glob"),
		maxResults,
		auditMetaFromContext(c),
	)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, toSearchResponse(res))
}

// GetQuota godoc
// @Summary 查询当前用户工作区配额
// @Tags workspace
// @Produce json
// @Security BearerAuth
// @Success 200 {object} WorkspaceQuotaResponseDoc
// @Router /workspace/quota [get]
func (h *Handler) GetQuota(c *gin.Context) {
	res, err := h.service.GetQuota(
		c.Request.Context(),
		middleware.MustUserID(c),
		auditMetaFromContext(c),
	)
	if err != nil {
		handleWorkspaceError(c, err)
		return
	}
	response.Success(c, toQuotaResponse(res))
}

func handleWorkspaceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, appworkspace.ErrWorkspaceDisabled):
		middleware.WriteFeatureDisabled(c, "agentWorkspace")
	case errors.Is(err, appworkspace.ErrInvalidInput), errors.Is(err, appworkspace.ErrInvalidPath):
		response.ErrorFrom(c, http.StatusBadRequest, err)
	case errors.Is(err, appworkspace.ErrForbiddenPath):
		response.ErrorFrom(c, http.StatusForbidden, err)
	case errors.Is(err, appworkspace.ErrEntryNotFound):
		response.ErrorFrom(c, http.StatusNotFound, err)
	case errors.Is(err, appworkspace.ErrConflict):
		response.ErrorFrom(c, http.StatusConflict, err)
	case errors.Is(err, appworkspace.ErrFileTooLarge):
		response.ErrorFrom(c, http.StatusRequestEntityTooLarge, err)
	case errors.Is(err, appworkspace.ErrQuotaExceeded):
		response.ErrorFrom(c, http.StatusInsufficientStorage, err)
	case errors.Is(err, appworkspace.ErrWorkspaceUnavailable):
		response.ErrorFrom(c, http.StatusServiceUnavailable, err)
	default:
		response.InternalError(c, err)
	}
}
