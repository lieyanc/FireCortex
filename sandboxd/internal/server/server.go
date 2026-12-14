package server

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/scheduler"
)

const (
	maxControlBodyBytes int64 = 4 << 20  // 4 MiB
	maxFileBodyBytes    int64 = 64 << 20 // 64 MiB (accommodates base64-encoded files up to ~48 MiB)
)

// Server exposes the Wire Contract v1 HTTP/JSON + SSE API for workspace FS and sandbox execution.
type Server struct {
	fsSvc     *wsfs.Service
	sched     *scheduler.Scheduler
	audit     *audit.Logger
	authToken string
	mux       *http.ServeMux
}

// New constructs a new Server implementing Wire Contract v1.
func New(fsSvc *wsfs.Service, sched *scheduler.Scheduler, auditLogger *audit.Logger, authToken string) *Server {
	s := &Server{
		fsSvc:     fsSvc,
		sched:     sched,
		audit:     auditLogger,
		authToken: authToken,
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /v1/stats", s.withAuth(s.handleStats))

	s.mux.HandleFunc("GET /v1/workspaces/{userID}/entries", s.withAuth(s.handleListEntries))
	s.mux.HandleFunc("GET /v1/workspaces/{userID}/file", s.withAuth(s.handleReadFile))
	s.mux.HandleFunc("PUT /v1/workspaces/{userID}/file", s.withAuth(s.handleWriteFile))
	s.mux.HandleFunc("DELETE /v1/workspaces/{userID}/entry", s.withAuth(s.handleDeleteEntry))
	s.mux.HandleFunc("POST /v1/workspaces/{userID}/move", s.withAuth(s.handleMoveEntry))
	s.mux.HandleFunc("GET /v1/workspaces/{userID}/search", s.withAuth(s.handleSearchFiles))
	s.mux.HandleFunc("GET /v1/workspaces/{userID}/quota", s.withAuth(s.handleGetQuota))

	s.mux.HandleFunc("POST /v1/sandboxes/exec", s.withAuth(s.handleExec))
	s.mux.HandleFunc("POST /v1/sandboxes/exec/stream", s.withAuth(s.handleExecStream))
	s.mux.HandleFunc("POST /v1/sandboxes/release", s.withAuth(s.handleRelease))
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.authToken != "" {
			header := r.Header.Get("Authorization")
			const prefix = "Bearer "
			if !strings.HasPrefix(header, prefix) {
				s.auditAuthFailure(r, "missing bearer token")
				writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
				return
			}
			provided := header[len(prefix):]
			if subtle.ConstantTimeCompare([]byte(provided), []byte(s.authToken)) != 1 {
				s.auditAuthFailure(r, "invalid bearer token")
				writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) auditAuthFailure(r *http.Request, reason string) {
	s.audit.Log(audit.Event{
		Level:          "warn",
		Event:          audit.EventAuthRejected,
		UserID:         r.PathValue("userID"),
		ConversationID: r.Header.Get("X-Conversation-Id"),
		RequestID:      r.Header.Get("X-Request-Id"),
		Path:           r.URL.Path,
		ErrorCode:      "unauthorized",
		Message:        reason,
	})
}

func workspaceAuditCtx(r *http.Request) context.Context {
	return wsfs.WithAuditMeta(r.Context(), wsfs.AuditMeta{
		ConversationID: r.Header.Get("X-Conversation-Id"),
		RequestID:      r.Header.Get("X-Request-Id"),
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleStats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.sched.Stats())
}

func (s *Server) handleListEntries(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	q := r.URL.Query()
	reqPath := q.Get("path")
	depth := 1
	if rawDepth := q.Get("depth"); rawDepth != "" {
		v, err := strconv.Atoi(rawDepth)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "depth must be a non-negative integer")
			return
		}
		depth = v
	}

	res, err := s.fsSvc.ListEntries(workspaceAuditCtx(r), userID, reqPath, depth)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type readFileResponse struct {
	Path          string    `json:"path"`
	ContentBase64 string    `json:"contentBase64"`
	Size          int64     `json:"size"`
	Offset        int64     `json:"offset"`
	Truncated     bool      `json:"truncated"`
	MimeType      string    `json:"mimeType"`
	ModTime       time.Time `json:"modTime"`
}

func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	q := r.URL.Query()
	reqPath := q.Get("path")

	var offset int64
	if rawOffset := q.Get("offset"); rawOffset != "" {
		v, err := strconv.ParseInt(rawOffset, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "offset must be a non-negative integer")
			return
		}
		offset = v
	}
	var limit int64
	if rawLimit := q.Get("limit"); rawLimit != "" {
		v, err := strconv.ParseInt(rawLimit, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be a non-negative integer")
			return
		}
		limit = v
	}

	res, err := s.fsSvc.ReadFile(workspaceAuditCtx(r), userID, reqPath, offset, limit)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, readFileResponse{
		Path:          res.Path,
		ContentBase64: base64.StdEncoding.EncodeToString(res.Content),
		Size:          res.Size,
		Offset:        res.Offset,
		Truncated:     res.Truncated,
		MimeType:      res.MimeType,
		ModTime:       res.ModTime,
	})
}

type writeFileRequest struct {
	Path          string `json:"path"`
	ContentBase64 string `json:"contentBase64"`
	CreateDirs    bool   `json:"createDirs"`
}

func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	var req writeFileRequest
	if err := decodeJSONBody(w, r, maxFileBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	content, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_base64", "contentBase64 is not valid base64")
		return
	}

	res, err := s.fsSvc.WriteFile(workspaceAuditCtx(r), userID, req.Path, content, req.CreateDirs)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteEntry(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	q := r.URL.Query()
	reqPath := q.Get("path")
	recursive := false
	if rawRec := q.Get("recursive"); rawRec != "" {
		v, err := strconv.ParseBool(rawRec)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "recursive must be a boolean")
			return
		}
		recursive = v
	}

	if err := s.fsSvc.DeleteEntry(workspaceAuditCtx(r), userID, reqPath, recursive); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

type moveEntryRequest struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

func (s *Server) handleMoveEntry(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	var req moveEntryRequest
	if err := decodeJSONBody(w, r, maxControlBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.fsSvc.MoveEntry(workspaceAuditCtx(r), userID, req.Src, req.Dst)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSearchFiles(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	q := r.URL.Query()
	query := q.Get("query")
	globPattern := q.Get("glob")
	maxResults := 0
	if rawMax := q.Get("maxResults"); rawMax != "" {
		v, err := strconv.Atoi(rawMax)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "maxResults must be a non-negative integer")
			return
		}
		maxResults = v
	}

	res, err := s.fsSvc.SearchFiles(workspaceAuditCtx(r), userID, query, globPattern, maxResults)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetQuota(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	res, err := s.fsSvc.GetQuota(workspaceAuditCtx(r), userID)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type execRequestDTO struct {
	UserID         string            `json:"userId"`
	SessionID      string            `json:"sessionId"`
	ConversationID string            `json:"conversationId"`
	RequestID      string            `json:"requestId"`
	Command        string            `json:"command"`
	Workdir        string            `json:"workdir"`
	Env            map[string]string `json:"env"`
	TimeoutMS      int64             `json:"timeoutMs"`
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	var req execRequestDTO
	if err := decodeJSONBody(w, r, maxControlBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	out, err := s.sched.Exec(r.Context(), scheduler.ExecInput{
		UserID:         req.UserID,
		SessionID:      req.SessionID,
		ConversationID: req.ConversationID,
		RequestID:      req.RequestID,
		Command:        req.Command,
		Workdir:        req.Workdir,
		Env:            req.Env,
		TimeoutMS:      req.TimeoutMS,
	})
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleExecStream(w http.ResponseWriter, r *http.Request) {
	var req execRequestDTO
	if err := decodeJSONBody(w, r, maxControlBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "response writer does not support streaming")
		return
	}

	var sseMu sync.Mutex
	headersSent := false

	startSSELocked := func() {
		if headersSent {
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("Connection", "keep-alive")
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		headersSent = true
	}

	writeSSE := func(eventName string, payload any) {
		data, err := json.Marshal(payload)
		if err != nil {
			return
		}
		sseMu.Lock()
		defer sseMu.Unlock()
		startSSELocked()
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, data)
		flusher.Flush()
	}

	out, err := s.sched.ExecStream(r.Context(), scheduler.ExecInput{
		UserID:         req.UserID,
		SessionID:      req.SessionID,
		ConversationID: req.ConversationID,
		RequestID:      req.RequestID,
		Command:        req.Command,
		Workdir:        req.Workdir,
		Env:            req.Env,
		TimeoutMS:      req.TimeoutMS,
	}, scheduler.StreamCallbacks{
		OnStarted: func(sandboxID string, reused bool) {
			writeSSE("started", map[string]any{
				"sandboxId": sandboxID,
				"reused":    reused,
			})
		},
		OnStdout: func(chunk string) {
			writeSSE("stdout", map[string]string{"chunk": chunk})
		},
		OnStderr: func(chunk string) {
			writeSSE("stderr", map[string]string{"chunk": chunk})
		},
	})

	if err != nil {
		sseMu.Lock()
		alreadyStreaming := headersSent
		sseMu.Unlock()
		if !alreadyStreaming {
			writeMappedError(w, err)
			return
		}
		_, code, msg := mapError(err)
		writeSSE("error", map[string]string{
			"code":    code,
			"message": msg,
		})
		return
	}

	writeSSE("result", out)
}

type releaseRequestDTO struct {
	UserID    string `json:"userId"`
	SessionID string `json:"sessionId"`
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	var req releaseRequestDTO
	if err := decodeJSONBody(w, r, maxControlBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	released, err := s.sched.ReleaseSession(r.Context(), req.UserID, req.SessionID)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"released": released})
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal_error","message":"failed to encode response"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{
		Error: errorBody{
			Code:    code,
			Message: message,
		},
	})
}

func writeMappedError(w http.ResponseWriter, err error) {
	status, code, msg := mapError(err)
	writeError(w, status, code, msg)
}

func mapError(err error) (status int, code string, message string) {
	switch {
	case wsfs.IsQuotaExceeded(err):
		return http.StatusInsufficientStorage, "quota_exceeded", err.Error()
	case errors.Is(err, wsfs.ErrSymlinkEscape):
		return http.StatusForbidden, "symlink_escape", err.Error()
	case errors.Is(err, wsfs.ErrInvalidUserID):
		return http.StatusBadRequest, "invalid_user_id", err.Error()
	case errors.Is(err, wsfs.ErrInvalidPath):
		return http.StatusBadRequest, "invalid_path", err.Error()
	case errors.Is(err, wsfs.ErrInvalidArgument), errors.Is(err, scheduler.ErrInvalidRequest):
		return http.StatusBadRequest, "invalid_request", err.Error()
	case errors.Is(err, wsfs.ErrIsDirectory):
		return http.StatusBadRequest, "is_directory", err.Error()
	case errors.Is(err, wsfs.ErrNotDirectory):
		return http.StatusBadRequest, "not_directory", err.Error()
	case errors.Is(err, wsfs.ErrNotRegularFile):
		return http.StatusBadRequest, "not_regular_file", err.Error()
	case errors.Is(err, wsfs.ErrDirectoryNotEmpty):
		return http.StatusBadRequest, "directory_not_empty", err.Error()
	case errors.Is(err, wsfs.ErrNotFound):
		return http.StatusNotFound, "not_found", err.Error()
	case errors.Is(err, scheduler.ErrQueueFull):
		return http.StatusTooManyRequests, "queue_full", err.Error()
	case errors.Is(err, scheduler.ErrQueueTimeout):
		return http.StatusServiceUnavailable, "queue_timeout", err.Error()
	case errors.Is(err, scheduler.ErrSchedulerStopped):
		return http.StatusServiceUnavailable, "service_unavailable", err.Error()
	case errors.Is(err, context.Canceled):
		return http.StatusServiceUnavailable, "request_canceled", "request canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "deadline_exceeded", "request deadline exceeded"
	default:
		return http.StatusInternalServerError, "internal_error", err.Error()
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
}
