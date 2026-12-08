package models

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	olderThanRe  = regexp.MustCompile(`^\d+d$`)
	dateRe       = regexp.MustCompile(`^\d{4}/\d{2}/\d{2}$`)
	largerThanRe = regexp.MustCompile(`(?i)^\d+[KMG]$`)
	validCats    = map[string]bool{
		"primary":    true,
		"social":     true,
		"promotions": true,
		"updates":    true,
		"forums":     true,
	}
)

// Filters represents optional Gmail query filters sent by the frontend.
type Filters struct {
	OlderThan  *string `json:"older_than,omitempty"`
	AfterDate  *string `json:"after_date,omitempty"`
	BeforeDate *string `json:"before_date,omitempty"`
	LargerThan *string `json:"larger_than,omitempty"`
	Category   *string `json:"category,omitempty"`
	Sender     *string `json:"sender,omitempty"`
	Label      *string `json:"label,omitempty"`
}

// NormalizeAndValidate coerces empty strings to nil and validates all non-empty fields.
func (f *Filters) NormalizeAndValidate() error {
	if f == nil {
		return nil
	}

	f.OlderThan = emptyToNil(f.OlderThan)
	if f.OlderThan != nil && !olderThanRe.MatchString(*f.OlderThan) {
		return fmt.Errorf("older_than must match format like '30d' (digits followed by 'd')")
	}

	f.AfterDate = emptyToNil(f.AfterDate)
	if f.AfterDate != nil && !dateRe.MatchString(*f.AfterDate) {
		return fmt.Errorf("after_date must match YYYY/MM/DD format")
	}

	f.BeforeDate = emptyToNil(f.BeforeDate)
	if f.BeforeDate != nil && !dateRe.MatchString(*f.BeforeDate) {
		return fmt.Errorf("before_date must match YYYY/MM/DD format")
	}

	f.LargerThan = emptyToNil(f.LargerThan)
	if f.LargerThan != nil && !largerThanRe.MatchString(*f.LargerThan) {
		return fmt.Errorf("larger_than must match format like '5M' (digits followed by K, M, or G)")
	}

	f.Category = emptyToNil(f.Category)
	if f.Category != nil {
		lower := strings.ToLower(*f.Category)
		if !validCats[lower] {
			return fmt.Errorf("category must be one of: primary, social, promotions, updates, forums")
		}
		f.Category = &lower
	}

	if f.Sender != nil {
		trimmed := strings.TrimSpace(*f.Sender)
		if trimmed == "" {
			f.Sender = nil
		} else {
			if !strings.Contains(trimmed, "@") && !strings.Contains(trimmed, ".") {
				return fmt.Errorf("sender must be a valid email address or domain")
			}
			f.Sender = &trimmed
		}
	}

	f.Label = emptyToNil(f.Label)
	return nil
}

func emptyToNil(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	return p
}

// --- Request Models ---

type ScanRequest struct {
	Limit   *int     `json:"limit"`
	Filters *Filters `json:"filters"`
}

type UnsubscribeRequest struct {
	Domain string `json:"domain"`
	Link   string `json:"link"`
}

type MarkReadRequest struct {
	Count   *int     `json:"count"`
	Filters *Filters `json:"filters"`
}

type DeleteScanRequest struct {
	Limit   *int     `json:"limit"`
	Filters *Filters `json:"filters"`
}

type DeleteEmailsRequest struct {
	Sender string `json:"sender"`
}

type DeleteBulkRequest struct {
	Senders []string `json:"senders"`
}

type DownloadRequest struct {
	Senders []string `json:"senders"`
}

type CreateLabelRequest struct {
	Name string `json:"name"`
}

type LabelSendersRequest struct {
	LabelID string   `json:"label_id"`
	Senders []string `json:"senders"`
}

type ArchiveRequest struct {
	Senders []string `json:"senders"`
}

type MarkImportantRequest struct {
	Senders   []string `json:"senders"`
	Important *bool    `json:"important"`
}

// --- Auth & Status Models ---

type AuthStatus struct {
	Email    *string `json:"email"`
	LoggedIn bool    `json:"logged_in"`
}

type WebAuthStatus struct {
	NeedsSetup     bool    `json:"needs_setup"`
	WebAuthMode    bool    `json:"web_auth_mode"`
	HasCredentials bool    `json:"has_credentials"`
	PendingAuthURL *string `json:"pending_auth_url"`
}

type SignOutResult struct {
	Success        bool   `json:"success"`
	Message        string `json:"message"`
	ResultsCleared bool   `json:"results_cleared"`
}

type ScanStatus struct {
	Progress int     `json:"progress"`
	Message  string  `json:"message"`
	Done     bool    `json:"done"`
	Error    *string `json:"error"`
}

type ScanResult struct {
	Domain    string   `json:"domain"`
	Link      *string  `json:"link"`
	Count     int      `json:"count"`
	Subjects  []string `json:"subjects"`
	Type      *string  `json:"type"`
	Sender    string   `json:"sender"`
	Email     string   `json:"email"`
	FirstDate *string  `json:"first_date"`
	LastDate  *string  `json:"last_date"`
	TotalSize int64    `json:"total_size,omitempty"`
	LabelIDs  []string `json:"label_ids,omitempty"`
}

type MarkReadStatus struct {
	Progress    int     `json:"progress"`
	Message     string  `json:"message"`
	Done        bool    `json:"done"`
	Error       *string `json:"error"`
	MarkedCount int     `json:"marked_count"`
}

type DeleteScanResult struct {
	Email      string   `json:"email"`
	Count      int      `json:"count"`
	Sender     string   `json:"sender"`
	Subjects   []string `json:"subjects"`
	FirstDate  *string  `json:"first_date"`
	LastDate   *string  `json:"last_date"`
	MessageIDs []string `json:"message_ids"`
	TotalSize  int64    `json:"total_size"`
	LabelIDs   []string `json:"label_ids,omitempty"`
}

type DeleteBulkStatus struct {
	Progress      int     `json:"progress"`
	Message       string  `json:"message"`
	Done          bool    `json:"done"`
	Error         *string `json:"error"`
	DeletedCount  int     `json:"deleted_count"`
	TotalSenders  int     `json:"total_senders"`
	CurrentSender int     `json:"current_sender"`
}

type DownloadStatus struct {
	Progress     int     `json:"progress"`
	Message      string  `json:"message"`
	Done         bool    `json:"done"`
	Error        *string `json:"error"`
	TotalEmails  int     `json:"total_emails"`
	FetchedCount int     `json:"fetched_count"`
	CSVData      *string `json:"-"`
}

type LabelOperationStatus struct {
	Progress      int     `json:"progress"`
	Message       string  `json:"message"`
	Done          bool    `json:"done"`
	Error         *string `json:"error"`
	AffectedCount int     `json:"affected_count"`
	TotalSenders  int     `json:"total_senders"`
	CurrentSender int     `json:"current_sender"`
}

type ArchiveStatus struct {
	Progress      int     `json:"progress"`
	Message       string  `json:"message"`
	Done          bool    `json:"done"`
	Error         *string `json:"error"`
	ArchivedCount int     `json:"archived_count"`
	TotalSenders  int     `json:"total_senders"`
	CurrentSender int     `json:"current_sender"`
}

type ImportantStatus struct {
	Progress      int     `json:"progress"`
	Message       string  `json:"message"`
	Done          bool    `json:"done"`
	Error         *string `json:"error"`
	AffectedCount int     `json:"affected_count"`
	TotalSenders  int     `json:"total_senders"`
	CurrentSender int     `json:"current_sender"`
}

// --- Operation Response Models ---

type UnsubscribeResult struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Domain  string `json:"domain,omitempty"`
	Type    string `json:"type,omitempty"`
}

type DeleteEmailsResult struct {
	Success   bool   `json:"success"`
	Deleted   int    `json:"deleted"`
	SizeFreed int64  `json:"size_freed"`
	Message   string `json:"message"`
}

type UnreadCountResult struct {
	Count int    `json:"count"`
	Error string `json:"error,omitempty"`
}

type LabelInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type LabelsListResult struct {
	Success      bool        `json:"success"`
	SystemLabels []LabelInfo `json:"system_labels,omitempty"`
	UserLabels   []LabelInfo `json:"user_labels,omitempty"`
	Labels       []LabelInfo `json:"labels,omitempty"`
	Error        *string     `json:"error"`
}

type CreateLabelResult struct {
	Success bool       `json:"success"`
	Label   *LabelInfo `json:"label"`
	Error   *string    `json:"error"`
}

type DeleteLabelResult struct {
	Success bool    `json:"success"`
	Error   *string `json:"error"`
}

// StrPtr returns a pointer to s.
func StrPtr(s string) *string {
	return &s
}
