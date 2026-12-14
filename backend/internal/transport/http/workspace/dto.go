package workspace

import (
	"encoding/base64"
	"time"
	"unicode/utf8"

	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
)

// WorkspaceEntryResponse 表示工作区中的单个文件或目录条目。
type WorkspaceEntryResponse struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	IsDir    bool      `json:"isDir"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"`
	MimeType string    `json:"mimeType"`
}

// WorkspaceListEntriesResponse 是列出目录条目的响应载荷。
type WorkspaceListEntriesResponse struct {
	Path    string                   `json:"path"`
	Entries []WorkspaceEntryResponse `json:"entries"`
}

// WorkspaceListEntriesResponseDoc 供 Swagger 描述带信封的目录响应。
type WorkspaceListEntriesResponseDoc struct {
	ErrorMsg string                       `json:"errorMsg"`
	Data     WorkspaceListEntriesResponse `json:"data"`
}

// WorkspaceReadFileResponse 是读取工作区文件的响应载荷。
type WorkspaceReadFileResponse struct {
	Path          string    `json:"path"`
	Content       string    `json:"content,omitempty"`
	ContentBase64 string    `json:"contentBase64"`
	IsBinary      bool      `json:"isBinary"`
	Size          int64     `json:"size"`
	Offset        int64     `json:"offset"`
	Truncated     bool      `json:"truncated"`
	MimeType      string    `json:"mimeType"`
	ModTime       time.Time `json:"modTime"`
}

// WorkspaceReadFileResponseDoc 供 Swagger 描述带信封的文件读取响应。
type WorkspaceReadFileResponseDoc struct {
	ErrorMsg string                    `json:"errorMsg"`
	Data     WorkspaceReadFileResponse `json:"data"`
}

// WorkspaceWriteFileRequest 是写入工作区文件的请求体（支持纯文本或 base64）。
type WorkspaceWriteFileRequest struct {
	Path          string `json:"path" binding:"required"`
	Content       string `json:"content"`
	ContentBase64 string `json:"contentBase64"`
	CreateDirs    *bool  `json:"createDirs"`
}

// WorkspaceWriteFileResponse 是写入或上传工作区文件的响应载荷。
type WorkspaceWriteFileResponse struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// WorkspaceWriteFileResponseDoc 供 Swagger 描述带信封的文件写入响应。
type WorkspaceWriteFileResponseDoc struct {
	ErrorMsg string                     `json:"errorMsg"`
	Data     WorkspaceWriteFileResponse `json:"data"`
}

// WorkspaceDeleteEntryResponse 是删除工作区条目的响应载荷。
type WorkspaceDeleteEntryResponse struct {
	Deleted bool `json:"deleted"`
}

// WorkspaceDeleteEntryResponseDoc 供 Swagger 描述带信封的删除响应。
type WorkspaceDeleteEntryResponseDoc struct {
	ErrorMsg string                       `json:"errorMsg"`
	Data     WorkspaceDeleteEntryResponse `json:"data"`
}

// WorkspaceMoveEntryRequest 是移动或重命名工作区条目的请求体。
type WorkspaceMoveEntryRequest struct {
	Src string `json:"src" binding:"required"`
	Dst string `json:"dst" binding:"required"`
}

// WorkspaceMoveEntryResponse 是移动或重命名工作区条目的响应载荷。
type WorkspaceMoveEntryResponse struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

// WorkspaceMoveEntryResponseDoc 供 Swagger 描述带信封的移动响应。
type WorkspaceMoveEntryResponseDoc struct {
	ErrorMsg string                     `json:"errorMsg"`
	Data     WorkspaceMoveEntryResponse `json:"data"`
}

// WorkspaceSearchMatchResponse 表示单条搜索命中。
type WorkspaceSearchMatchResponse struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

// WorkspaceSearchResponse 是工作区全文检索响应载荷。
type WorkspaceSearchResponse struct {
	Matches   []WorkspaceSearchMatchResponse `json:"matches"`
	Truncated bool                           `json:"truncated"`
}

// WorkspaceSearchResponseDoc 供 Swagger 描述带信封的搜索响应。
type WorkspaceSearchResponseDoc struct {
	ErrorMsg string                  `json:"errorMsg"`
	Data     WorkspaceSearchResponse `json:"data"`
}

// WorkspaceQuotaResponse 是用户工作区容量与 Inode 配额响应载荷。
type WorkspaceQuotaResponse struct {
	UsedBytes  int64 `json:"usedBytes"`
	MaxBytes   int64 `json:"maxBytes"`
	UsedInodes int64 `json:"usedInodes"`
	MaxInodes  int64 `json:"maxInodes"`
}

// WorkspaceQuotaResponseDoc 供 Swagger 描述带信封的配额响应。
type WorkspaceQuotaResponseDoc struct {
	ErrorMsg string                 `json:"errorMsg"`
	Data     WorkspaceQuotaResponse `json:"data"`
}

func toListEntriesResponse(res *portworkspace.ListEntriesResult) WorkspaceListEntriesResponse {
	entries := make([]WorkspaceEntryResponse, 0, len(res.Entries))
	for _, item := range res.Entries {
		entries = append(entries, WorkspaceEntryResponse{
			Name:     item.Name,
			Path:     item.Path,
			IsDir:    item.IsDir,
			Size:     item.Size,
			ModTime:  item.ModTime,
			MimeType: item.MimeType,
		})
	}
	return WorkspaceListEntriesResponse{
		Path:    res.Path,
		Entries: entries,
	}
}

func toReadFileResponse(res *portworkspace.ReadFileResult) WorkspaceReadFileResponse {
	isBinary := !utf8.Valid(res.Content)
	textContent := ""
	if !isBinary {
		textContent = string(res.Content)
	}
	return WorkspaceReadFileResponse{
		Path:          res.Path,
		Content:       textContent,
		ContentBase64: base64.StdEncoding.EncodeToString(res.Content),
		IsBinary:      isBinary,
		Size:          res.Size,
		Offset:        res.Offset,
		Truncated:     res.Truncated,
		MimeType:      res.MimeType,
		ModTime:       res.ModTime,
	}
}

func toWriteFileResponse(res *portworkspace.WriteFileResult) WorkspaceWriteFileResponse {
	return WorkspaceWriteFileResponse{
		Path:    res.Path,
		Size:    res.Size,
		ModTime: res.ModTime,
	}
}

func toSearchResponse(res *portworkspace.SearchResult) WorkspaceSearchResponse {
	matches := make([]WorkspaceSearchMatchResponse, 0, len(res.Matches))
	for _, m := range res.Matches {
		matches = append(matches, WorkspaceSearchMatchResponse{
			Path:    m.Path,
			Line:    m.Line,
			Snippet: m.Snippet,
		})
	}
	return WorkspaceSearchResponse{
		Matches:   matches,
		Truncated: res.Truncated,
	}
}

func toQuotaResponse(res *portworkspace.Quota) WorkspaceQuotaResponse {
	return WorkspaceQuotaResponse{
		UsedBytes:  res.UsedBytes,
		MaxBytes:   res.MaxBytes,
		UsedInodes: res.UsedInodes,
		MaxInodes:  res.MaxInodes,
	}
}
