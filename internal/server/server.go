package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
	"github.com/bloxsome/gmail-cleaner-go/web"
)

// AuthService abstracts authentication operations for the HTTP server.
// *auth.Manager satisfies this interface.
type AuthService interface {
	CheckLoginStatus(ctx context.Context) models.AuthStatus
	GetWebAuthStatus() models.WebAuthStatus
	GetGmailClient(ctx context.Context) (gmail.Client, string)
	SignOut() models.SignOutResult
}

// GmailService abstracts Gmail operations for the HTTP server.
// *gmail.Service satisfies this interface.
type GmailService interface {
	ScanEmails(ctx context.Context, limit int, filters *models.Filters)
	UnsubscribeSingle(ctx context.Context, domain, link string) models.UnsubscribeResult
	ScanSendersForDelete(ctx context.Context, limit int, filters *models.Filters)
	DeleteEmailsBySender(ctx context.Context, sender string) models.DeleteEmailsResult
	DeleteEmailsBulkBackground(ctx context.Context, senders []string)
	GetUnreadCount(ctx context.Context) models.UnreadCountResult
	MarkEmailsAsRead(ctx context.Context, count int, filters *models.Filters)
	ArchiveEmailsBackground(ctx context.Context, senders []string)
	MarkImportantBackground(ctx context.Context, senders []string, important bool)
	GetLabels(ctx context.Context) models.LabelsListResult
	CreateLabel(ctx context.Context, name string) models.CreateLabelResult
	DeleteLabel(ctx context.Context, labelID string) models.DeleteLabelResult
	ApplyLabelToSendersBackground(ctx context.Context, labelID string, senders []string)
	RemoveLabelFromSendersBackground(ctx context.Context, labelID string, senders []string)
	DownloadEmailsBackground(ctx context.Context, senders []string)
}

type indexTemplateData struct {
	CacheBust string
	Version   string
	CSRFToken string
}

// Server serves the Gmail Cleaner web UI and JSON API.
type Server struct {
	cfg       *config.Settings
	state     *state.AppState
	auth      AuthService
	gmail     GmailService
	mux       *http.ServeMux
	handler   http.Handler
	indexTmpl *template.Template
	cacheBust string
	version   string
	sessions  *sessionStore
	appCtx    context.Context
	opsMu     sync.Mutex
	activeOps map[string]bool
}

// New constructs a configured HTTP Server with all UI, static, action, and status routes.
func New(cfg *config.Settings, st *state.AppState, authSvc AuthService, gmailSvc GmailService) (*Server, error) {
	tmpl, err := template.ParseFS(web.Assets, "templates/index.html")
	if err != nil {
		return nil, fmt.Errorf("parse index template: %w", err)
	}

	staticFS, err := fs.Sub(web.Assets, "static")
	if err != nil {
		return nil, fmt.Errorf("load static assets: %w", err)
	}

	version := "1.0.0"
	if cfg != nil && cfg.AppVersion != "" {
		version = cfg.AppVersion
	}

	s := &Server{
		cfg:       cfg,
		state:     st,
		auth:      authSvc,
		gmail:     gmailSvc,
		mux:       http.NewServeMux(),
		indexTmpl: tmpl,
		version:   version,
		cacheBust: fmt.Sprintf("%s-%d", version, time.Now().UTC().Unix()),
		sessions:  newSessionStore(),
		appCtx:    context.Background(),
		activeOps: make(map[string]bool),
	}

	s.registerRoutes(staticFS)
	s.handler = s.securityMiddleware(s.mux)
	return s, nil
}

// SetAppContext configures the cancellable context used for background Gmail operations.
func (s *Server) SetAppContext(ctx context.Context) {
	if ctx != nil {
		s.appCtx = ctx
	}
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) registerRoutes(staticFS fs.FS) {
	// UI & static assets
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFS)))

	// Action routes (15)
	s.mux.HandleFunc("POST /api/scan", s.handleScan)
	s.mux.HandleFunc("POST /api/sign-in", s.handleSignIn)
	s.mux.HandleFunc("POST /api/sign-out", s.handleSignOut)
	s.mux.HandleFunc("POST /api/unsubscribe", s.handleUnsubscribe)
	s.mux.HandleFunc("POST /api/mark-read", s.handleMarkRead)
	s.mux.HandleFunc("POST /api/delete-scan", s.handleDeleteScan)
	s.mux.HandleFunc("POST /api/delete-emails", s.handleDeleteEmails)
	s.mux.HandleFunc("POST /api/delete-emails-bulk", s.handleDeleteEmailsBulk)
	s.mux.HandleFunc("POST /api/download-emails", s.handleDownloadEmails)
	s.mux.HandleFunc("POST /api/labels", s.handleCreateLabel)
	s.mux.HandleFunc("DELETE /api/labels/{label_id}", s.handleDeleteLabel)
	s.mux.HandleFunc("POST /api/apply-label", s.handleApplyLabel)
	s.mux.HandleFunc("POST /api/remove-label", s.handleRemoveLabel)
	s.mux.HandleFunc("POST /api/archive", s.handleArchive)
	s.mux.HandleFunc("POST /api/mark-important", s.handleMarkImportant)

	// Status & read routes (15)
	s.mux.HandleFunc("GET /api/status", s.handleStatus)
	s.mux.HandleFunc("GET /api/results", s.handleResults)
	s.mux.HandleFunc("GET /api/auth-status", s.handleAuthStatus)
	s.mux.HandleFunc("GET /api/web-auth-status", s.handleWebAuthStatus)
	s.mux.HandleFunc("GET /api/unread-count", s.handleUnreadCount)
	s.mux.HandleFunc("GET /api/mark-read-status", s.handleMarkReadStatus)
	s.mux.HandleFunc("GET /api/delete-scan-status", s.handleDeleteScanStatus)
	s.mux.HandleFunc("GET /api/delete-scan-results", s.handleDeleteScanResults)
	s.mux.HandleFunc("GET /api/download-status", s.handleDownloadStatus)
	s.mux.HandleFunc("GET /api/download-csv", s.handleDownloadCSV)
	s.mux.HandleFunc("GET /api/delete-bulk-status", s.handleDeleteBulkStatus)
	s.mux.HandleFunc("GET /api/labels", s.handleGetLabels)
	s.mux.HandleFunc("GET /api/label-operation-status", s.handleLabelOperationStatus)
	s.mux.HandleFunc("GET /api/archive-status", s.handleArchiveStatus)
	s.mux.HandleFunc("GET /api/important-status", s.handleImportantStatus)
}

// --- UI Handler ---

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	_, csrfToken, ok := s.ensureSession(w, r)
	if !ok {
		return
	}
	// Strip ?token=... from the browser URL after setting the HttpOnly session cookie.
	if r.URL.Query().Get("token") != "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	var buf bytes.Buffer
	data := indexTemplateData{
		CacheBust: s.cacheBust,
		Version:   s.version,
		CSRFToken: csrfToken,
	}
	if err := s.indexTmpl.Execute(&buf, data); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to render page")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// --- Action Handlers ---

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	var req models.ScanRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	limit := 500
	if req.Limit != nil {
		limit = *req.Limit
	}
	if limit < 1 || limit > 5000 {
		writeError(w, http.StatusUnprocessableEntity, "limit must be between 1 and 5000")
		return
	}
	if err := req.Filters.NormalizeAndValidate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	release, ok := s.tryStartOp("scan")
	if !ok {
		writeError(w, http.StatusConflict, "A scan operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.ScanEmails(s.appCtx, limit, req.Filters)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleSignIn(w http.ResponseWriter, r *http.Request) {
	if sid := sessionIDFromContext(r.Context()); sid != "" {
		s.state.SetPendingAuthOwner(sid)
	}
	go func() {
		_, _ = s.auth.GetGmailClient(s.appCtx)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "signing_in"})
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.auth.SignOut())
}

func (s *Server) handleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var req models.UnsubscribeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gmail.UnsubscribeSingle(r.Context(), req.Domain, req.Link))
}

func (s *Server) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	var req models.MarkReadRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	count := 100
	if req.Count != nil {
		count = *req.Count
	}
	if count < 0 || count > 100000 {
		writeError(w, http.StatusUnprocessableEntity, "count must be between 0 and 100000")
		return
	}
	if err := req.Filters.NormalizeAndValidate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	release, ok := s.tryStartOp("mark_read")
	if !ok {
		writeError(w, http.StatusConflict, "A mark-read operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.MarkEmailsAsRead(s.appCtx, count, req.Filters)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleDeleteScan(w http.ResponseWriter, r *http.Request) {
	var req models.DeleteScanRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	limit := 1000
	if req.Limit != nil {
		limit = *req.Limit
	}
	if limit < 1 || limit > 10000 {
		writeError(w, http.StatusUnprocessableEntity, "limit must be between 1 and 10000")
		return
	}
	if err := req.Filters.NormalizeAndValidate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	release, ok := s.tryStartOp("delete_scan")
	if !ok {
		writeError(w, http.StatusConflict, "A delete scan operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.ScanSendersForDelete(s.appCtx, limit, req.Filters)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleDeleteEmails(w http.ResponseWriter, r *http.Request) {
	var req models.DeleteEmailsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if strings.TrimSpace(req.Sender) == "" {
		writeError(w, http.StatusBadRequest, "Sender email is required")
		return
	}
	if len(req.Sender) > maxSenderLen {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("Sender value exceeds maximum length of %d characters", maxSenderLen))
		return
	}

	writeJSON(w, http.StatusOK, s.gmail.DeleteEmailsBySender(r.Context(), req.Sender))
}

func (s *Server) handleDeleteEmailsBulk(w http.ResponseWriter, r *http.Request) {
	var req models.DeleteBulkRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := validateSenders(req.Senders, false); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	release, ok := s.tryStartOp("delete_bulk")
	if !ok {
		writeError(w, http.StatusConflict, "A bulk delete operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.DeleteEmailsBulkBackground(s.appCtx, req.Senders)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleDownloadEmails(w http.ResponseWriter, r *http.Request) {
	var req models.DownloadRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := validateSenders(req.Senders, false); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	release, ok := s.tryStartOp("download")
	if !ok {
		writeError(w, http.StatusConflict, "A download operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.DownloadEmailsBackground(s.appCtx, req.Senders)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleCreateLabel(w http.ResponseWriter, r *http.Request) {
	var req models.CreateLabelRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	nameLen := utf8.RuneCountInString(req.Name)
	if nameLen < 1 || nameLen > 100 {
		writeError(w, http.StatusUnprocessableEntity, "name must be between 1 and 100 characters")
		return
	}

	writeJSON(w, http.StatusOK, s.gmail.CreateLabel(r.Context(), req.Name))
}

func (s *Server) handleDeleteLabel(w http.ResponseWriter, r *http.Request) {
	labelID := r.PathValue("label_id")
	if strings.TrimSpace(labelID) == "" {
		writeError(w, http.StatusBadRequest, "Label ID is required")
		return
	}

	writeJSON(w, http.StatusOK, s.gmail.DeleteLabel(r.Context(), labelID))
}

func (s *Server) handleApplyLabel(w http.ResponseWriter, r *http.Request) {
	var req models.LabelSendersRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if strings.TrimSpace(req.LabelID) == "" {
		writeError(w, http.StatusBadRequest, "Label ID is required")
		return
	}
	if err := validateSenders(req.Senders, true); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	release, ok := s.tryStartOp("label_op")
	if !ok {
		writeError(w, http.StatusConflict, "A label operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.ApplyLabelToSendersBackground(s.appCtx, req.LabelID, req.Senders)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleRemoveLabel(w http.ResponseWriter, r *http.Request) {
	var req models.LabelSendersRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if strings.TrimSpace(req.LabelID) == "" {
		writeError(w, http.StatusBadRequest, "Label ID is required")
		return
	}
	if err := validateSenders(req.Senders, true); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	release, ok := s.tryStartOp("label_op")
	if !ok {
		writeError(w, http.StatusConflict, "A label operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.RemoveLabelFromSendersBackground(s.appCtx, req.LabelID, req.Senders)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleArchive(w http.ResponseWriter, r *http.Request) {
	var req models.ArchiveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := validateSenders(req.Senders, true); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	release, ok := s.tryStartOp("archive")
	if !ok {
		writeError(w, http.StatusConflict, "An archive operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.ArchiveEmailsBackground(s.appCtx, req.Senders)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleMarkImportant(w http.ResponseWriter, r *http.Request) {
	var req models.MarkImportantRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := validateSenders(req.Senders, true); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	important := true
	if req.Important != nil {
		important = *req.Important
	}

	release, ok := s.tryStartOp("important")
	if !ok {
		writeError(w, http.StatusConflict, "A mark-important operation is already in progress")
		return
	}

	go func() {
		defer release()
		s.gmail.MarkImportantBackground(s.appCtx, req.Senders, important)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

// --- Status & Read Handlers ---

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetScanStatus())
}

func (s *Server) handleResults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetScanResults())
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.auth.CheckLoginStatus(r.Context()))
}

func (s *Server) handleWebAuthStatus(w http.ResponseWriter, r *http.Request) {
	status := s.auth.GetWebAuthStatus()
	if status.PendingAuthURL != nil {
		owner := s.state.GetPendingAuthOwner()
		sid := sessionIDFromContext(r.Context())
		if owner == "" || sid == "" || owner != sid {
			status.PendingAuthURL = nil
		}
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleUnreadCount(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.gmail.GetUnreadCount(r.Context()))
}

func (s *Server) handleMarkReadStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetMarkReadStatus())
}

func (s *Server) handleDeleteScanStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetDeleteScanStatus())
}

func (s *Server) handleDeleteScanResults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetDeleteScanResults())
}

func (s *Server) handleDownloadStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetDownloadStatus())
}

func (s *Server) handleDownloadCSV(w http.ResponseWriter, r *http.Request) {
	csvData := s.state.GetDownloadCSV()
	if csvData == nil || *csvData == "" {
		writeError(w, http.StatusNotFound, "No CSV data available")
		return
	}

	filename := fmt.Sprintf("emails-backup-%s.csv", time.Now().UTC().Format("2006-01-02-150405"))
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, *csvData)
}

func (s *Server) handleDeleteBulkStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetDeleteBulkStatus())
}

func (s *Server) handleGetLabels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.gmail.GetLabels(r.Context()))
}

func (s *Server) handleLabelOperationStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetLabelOperationStatus())
}

func (s *Server) handleArchiveStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetArchiveStatus())
}

func (s *Server) handleImportantStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.state.GetImportantStatus())
}

// --- Helpers ---

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, statusCode int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, statusCode int, detail string) {
	writeJSON(w, statusCode, map[string]string{"detail": detail})
}
