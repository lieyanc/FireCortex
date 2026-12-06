package admin

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/crypto/bcrypt"
)

const (
	openWebUIMaxAvatarBytes     = 2 << 20  // 2 MiB
	openWebUIMaxLocalFileBytes  = 50 << 20 // 50 MiB
	openWebUIMaxDataURIImgBytes = 10 << 20 // 10 MiB
)

// normalizeOpenWebUIBcryptHash 校验 OpenWebUI auth.password 是否为合法 bcrypt 哈希，并将 $2y$ 规整为 Go bcrypt 兼容的 $2b$。
func normalizeOpenWebUIBcryptHash(raw string) (string, bool) {
	hash := strings.TrimSpace(raw)
	if len(hash) < 59 || len(hash) > 100 {
		return "", false
	}
	if strings.HasPrefix(hash, "$2y$") {
		hash = "$2b$" + hash[4:]
	}
	if !strings.HasPrefix(hash, "$2a$") && !strings.HasPrefix(hash, "$2b$") {
		return "", false
	}
	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil || cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		return "", false
	}
	return hash, true
}

// decodeBase64DataURIImage 安全解析 data:image/...;base64,... 字符串，限制最大字节数并返回原始字节、MIME 与扩展名。
func decodeBase64DataURIImage(raw string, maxBytes int64) ([]byte, string, string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(trimmed), "data:image/") {
		return nil, "", "", false
	}
	comma := strings.IndexByte(trimmed, ',')
	if comma <= 5 || comma >= len(trimmed)-1 {
		return nil, "", "", false
	}
	header := strings.ToLower(trimmed[5:comma])
	if !strings.Contains(header, ";base64") {
		return nil, "", "", false
	}
	mediaType := strings.TrimSpace(strings.Split(header, ";")[0])
	var ext string
	switch mediaType {
	case "image/png":
		ext = ".png"
	case "image/jpeg", "image/jpg":
		mediaType = "image/jpeg"
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	default:
		return nil, "", "", false
	}
	payload := strings.TrimSpace(trimmed[comma+1:])
	if payload == "" {
		return nil, "", "", false
	}
	if maxBytes > 0 && int64(base64.StdEncoding.DecodedLen(len(payload))) > maxBytes+4 {
		return nil, "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(payload)
		if err != nil {
			return nil, "", "", false
		}
	}
	if len(decoded) == 0 || (maxBytes > 0 && int64(len(decoded)) > maxBytes) {
		return nil, "", "", false
	}
	return decoded, mediaType, ext, true
}

// readOpenWebUILocalFile 在指定的 dataDir 内安全读取 OpenWebUI 本地上传文件（防路径穿越与越界符号链接）。
func readOpenWebUILocalFile(dataDir string, rawPath string, sourceFileID string, filename string, maxBytes int64) ([]byte, string, bool) {
	rootDir := strings.TrimSpace(dataDir)
	if rootDir == "" {
		return nil, "", false
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, "", false
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, "", false
	}
	rootStat, err := os.Stat(realRoot)
	if err != nil || !rootStat.IsDir() {
		return nil, "", false
	}

	candidates := make([]string, 0, 4)
	trimmedPath := strings.TrimSpace(rawPath)
	if trimmedPath != "" {
		if filepath.IsAbs(trimmedPath) {
			// 若路径位于 dataDir 内直接尝试；同时尝试按文件名/uploads 相对路径在 dataDir/uploads 下定位（兼容容器内 /app/backend/data/uploads/... 映射）。
			candidates = append(candidates, trimmedPath)
			if base := filepath.Base(trimmedPath); base != "" && base != "." && base != string(filepath.Separator) {
				candidates = append(candidates, filepath.Join(realRoot, "uploads", base), filepath.Join(realRoot, base))
			}
		} else {
			candidates = append(candidates,
				filepath.Join(realRoot, trimmedPath),
				filepath.Join(realRoot, "uploads", trimmedPath),
			)
		}
	}
	if sourceFileID != "" && filename != "" {
		safeName := filepath.Base(strings.TrimSpace(filename))
		if safeName != "" && safeName != "." && safeName != string(filepath.Separator) {
			candidates = append(candidates,
				filepath.Join(realRoot, "uploads", sourceFileID+"_"+safeName),
				filepath.Join(realRoot, sourceFileID+"_"+safeName),
			)
		}
	}

	for _, candidate := range candidates {
		resolved, evalErr := filepath.EvalSymlinks(candidate)
		if evalErr != nil {
			continue
		}
		rel, relErr := filepath.Rel(realRoot, resolved)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || info.IsDir() || info.Size() <= 0 {
			continue
		}
		if maxBytes > 0 && info.Size() > maxBytes {
			continue
		}
		file, openErr := os.Open(resolved)
		if openErr != nil {
			continue
		}
		limit := maxBytes
		if limit <= 0 {
			limit = openWebUIMaxLocalFileBytes
		}
		data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
		_ = file.Close()
		if readErr != nil || len(data) == 0 || int64(len(data)) > limit {
			continue
		}
		detectedMIME := mime.TypeByExtension(strings.ToLower(filepath.Ext(resolved)))
		return data, detectedMIME, true
	}
	return nil, "", false
}

// resolveOpenWebUIResourceIsPublic 统一判断 OpenWebUI 的 prompt/skill/knowledge 资源是否为全局公开资源。
func resolveOpenWebUIResourceIsPublic(
	hasAccessGrantRows bool,
	publicAccessGrant bool,
	hasAccessControlCol bool,
	hasAccessControl bool,
	accessControlJSON string,
	hasAccessGrantTable bool,
) bool {
	if hasAccessGrantRows {
		return publicAccessGrant
	}
	if hasAccessControlCol {
		if !hasAccessControl {
			return true
		}
		trimmed := strings.TrimSpace(accessControlJSON)
		return strings.EqualFold(trimmed, "null")
	}
	if hasAccessGrantTable {
		return false
	}
	return true
}

// sanitizeOpenWebUISlugTrigger 将 OpenWebUI 命令/名称规范化为适合 FireCortex slash 触发词的紧凑文本。
func sanitizeOpenWebUISlugTrigger(raw string, fallback string, maxRunes int) string {
	clean := func(value string) string {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(value), "/"))
		if trimmed == "" {
			return ""
		}
		var b strings.Builder
		lastSep := false
		for _, r := range trimmed {
			if unicode.IsControl(r) {
				continue
			}
			if unicode.IsSpace(r) || r == '/' || r == '\\' {
				if b.Len() > 0 && !lastSep {
					b.WriteByte('-')
					lastSep = true
				}
				continue
			}
			b.WriteRune(r)
			lastSep = false
		}
		out := strings.Trim(b.String(), "-")
		return truncateRunes(out, maxRunes)
	}
	if v := clean(raw); v != "" {
		return v
	}
	return clean(fallback)
}

func extractOpenWebUIFileContentAndMIME(dataJSON string, metaJSON string) (string, string) {
	var textContent string
	if trimmed := strings.TrimSpace(dataJSON); trimmed != "" && !strings.EqualFold(trimmed, "null") {
		var payload struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
			textContent = strings.TrimSpace(payload.Content)
		}
	}
	var contentType string
	if trimmed := strings.TrimSpace(metaJSON); trimmed != "" && !strings.EqualFold(trimmed, "null") {
		var meta struct {
			ContentType string `json:"content_type"`
			MimeType    string `json:"mime_type"`
		}
		if err := json.Unmarshal([]byte(trimmed), &meta); err == nil {
			contentType = strings.TrimSpace(meta.ContentType)
			if contentType == "" {
				contentType = strings.TrimSpace(meta.MimeType)
			}
		}
	}
	return textContent, contentType
}
