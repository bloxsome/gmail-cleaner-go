package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

const (
	maxSendersPerRequest = 500
	maxSenderLen         = 320
)

type senderSummary struct {
	Email     string   `json:"email"`
	Sender    string   `json:"sender"`
	Count     int      `json:"count"`
	TotalSize int64    `json:"total_size"`
	Subjects  []string `json:"subjects"`
	FirstDate *string  `json:"first_date"`
	LastDate  *string  `json:"last_date"`
}

func (s *Server) registerTools() {
	// Read-only tools (always registered)
	s.registerTool(ToolDefinition{
		Name:        "scan_subscriptions",
		Description: "Scan Gmail for subscription/newsletter senders with unsubscribe headers. Returns metadata only (no raw email bodies).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of messages to scan (1..5000, default 500).",
					"minimum":     1,
					"maximum":     5000,
					"default":     500,
				},
				"filters": filtersSchema(),
			},
		},
	}, s.toolScanSubscriptions)

	s.registerTool(ToolDefinition{
		Name:        "scan_senders",
		Description: "Scan Gmail and group messages by sender with counts, total size, dates, and sample subjects.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of messages to scan (1..10000, default 1000).",
					"minimum":     1,
					"maximum":     10000,
					"default":     1000,
				},
				"filters": filtersSchema(),
			},
		},
	}, s.toolScanSenders)

	s.registerTool(ToolDefinition{
		Name:        "get_unread_count",
		Description: "Get the current count of unread messages in Gmail.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}, s.toolGetUnreadCount)

	s.registerTool(ToolDefinition{
		Name:        "list_labels",
		Description: "List all system and user-created Gmail labels.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}, s.toolListLabels)

	if !s.opts.AllowMutations {
		return
	}

	// Mutating tools (registered only when AllowMutations is true; all default to dry_run=true)
	s.registerTool(ToolDefinition{
		Name:        "unsubscribe_sender",
		Description: "Unsubscribe from a mailing list using its List-Unsubscribe link. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"domain": map[string]any{
					"type":        "string",
					"description": "Sender domain being unsubscribed.",
				},
				"link": map[string]any{
					"type":        "string",
					"description": "HTTP/HTTPS or mailto unsubscribe link from scan_subscriptions.",
				},
				"dry_run": dryRunSchema(),
			},
			"required": []string{"domain", "link"},
		},
	}, s.toolUnsubscribeSender)

	s.registerTool(ToolDefinition{
		Name:        "trash_by_sender",
		Description: "Move all emails from one or more senders to Trash. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"senders": sendersSchema(),
				"dry_run": dryRunSchema(),
			},
			"required": []string{"senders"},
		},
	}, s.toolTrashBySender)

	s.registerTool(ToolDefinition{
		Name:        "archive_by_sender",
		Description: "Archive emails from one or more senders (removes INBOX label). Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"senders": sendersSchema(),
				"dry_run": dryRunSchema(),
			},
			"required": []string{"senders"},
		},
	}, s.toolArchiveBySender)

	s.registerTool(ToolDefinition{
		Name:        "mark_as_read",
		Description: "Mark unread emails matching optional filters as read. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"count": map[string]any{
					"type":        "integer",
					"description": "Maximum number of unread emails to mark as read (0..100000, default 100).",
					"minimum":     0,
					"maximum":     100000,
					"default":     100,
				},
				"filters": filtersSchema(),
				"dry_run": dryRunSchema(),
			},
		},
	}, s.toolMarkAsRead)

	s.registerTool(ToolDefinition{
		Name:        "mark_important",
		Description: "Mark or unmark emails from one or more senders as important. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"senders": sendersSchema(),
				"important": map[string]any{
					"type":        "boolean",
					"description": "True to mark important, false to remove important (default true).",
					"default":     true,
				},
				"dry_run": dryRunSchema(),
			},
			"required": []string{"senders"},
		},
	}, s.toolMarkImportant)

	s.registerTool(ToolDefinition{
		Name:        "apply_label",
		Description: "Apply a Gmail label to emails from one or more senders. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"label_id": map[string]any{
					"type":        "string",
					"description": "Gmail label ID (from list_labels or create_label).",
				},
				"senders": sendersSchema(),
				"dry_run": dryRunSchema(),
			},
			"required": []string{"label_id", "senders"},
		},
	}, s.toolApplyLabel)

	s.registerTool(ToolDefinition{
		Name:        "remove_label",
		Description: "Remove a Gmail label from emails from one or more senders. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"label_id": map[string]any{
					"type":        "string",
					"description": "Gmail label ID to remove.",
				},
				"senders": sendersSchema(),
				"dry_run": dryRunSchema(),
			},
			"required": []string{"label_id", "senders"},
		},
	}, s.toolRemoveLabel)

	s.registerTool(ToolDefinition{
		Name:        "create_label",
		Description: "Create a new Gmail label. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{
					"type":        "string",
					"description": "Label name (1..100 characters).",
					"minLength":   1,
					"maxLength":   100,
				},
				"dry_run": dryRunSchema(),
			},
			"required": []string{"name"},
		},
	}, s.toolCreateLabel)

	s.registerTool(ToolDefinition{
		Name:        "delete_label",
		Description: "Delete a user-created Gmail label by ID. Defaults to dry_run=true.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"label_id": map[string]any{
					"type":        "string",
					"description": "Gmail label ID to delete.",
				},
				"dry_run": dryRunSchema(),
			},
			"required": []string{"label_id"},
		},
	}, s.toolDeleteLabel)
}

// --- Read-only Tool Handlers ---

func (s *Server) toolScanSubscriptions(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Limit   *int            `json:"limit"`
		Filters *models.Filters `json:"filters"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	limit := 500
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 5000 {
		return toolError("limit must be between 1 and 5000")
	}
	if err := validateFilters(args.Filters); err != nil {
		return toolError(err.Error())
	}

	s.gmail.ScanEmails(ctx, limit, args.Filters)
	status := s.state.GetScanStatus()
	results := s.state.GetScanResults()
	hasErr := status.Error != nil && *status.Error != ""
	return map[string]any{
		"status":  status,
		"results": results,
	}, hasErr
}

func (s *Server) toolScanSenders(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Limit   *int            `json:"limit"`
		Filters *models.Filters `json:"filters"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	limit := 1000
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 10000 {
		return toolError("limit must be between 1 and 10000")
	}
	if err := validateFilters(args.Filters); err != nil {
		return toolError(err.Error())
	}

	s.gmail.ScanSendersForDelete(ctx, limit, args.Filters)
	status := s.state.GetDeleteScanStatus()
	rawResults := s.state.GetDeleteScanResults()
	summaries := make([]senderSummary, 0, len(rawResults))
	for _, r := range rawResults {
		summaries = append(summaries, senderSummary{
			Email:     r.Email,
			Sender:    r.Sender,
			Count:     r.Count,
			TotalSize: r.TotalSize,
			Subjects:  r.Subjects,
			FirstDate: r.FirstDate,
			LastDate:  r.LastDate,
		})
	}
	hasErr := status.Error != nil && *status.Error != ""
	return map[string]any{
		"status":  status,
		"results": summaries,
	}, hasErr
}

func (s *Server) toolGetUnreadCount(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct{}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}
	res := s.gmail.GetUnreadCount(ctx)
	return res, res.Error != ""
}

func (s *Server) toolListLabels(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct{}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}
	res := s.gmail.GetLabels(ctx)
	hasErr := !res.Success || (res.Error != nil && *res.Error != "")
	return res, hasErr
}

// --- Mutating Tool Handlers (dry_run defaults to true) ---

func (s *Server) toolUnsubscribeSender(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Domain string `json:"domain"`
		Link   string `json:"link"`
		DryRun *bool  `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	domain := strings.TrimSpace(args.Domain)
	link := strings.TrimSpace(args.Link)
	if domain == "" {
		return toolError("domain is required")
	}
	if link == "" {
		return toolError("link is required")
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run": true,
			"action":  "unsubscribe_sender",
			"domain":  domain,
			"link":    link,
			"message": "Dry run: no unsubscribe request was sent. Re-run with dry_run=false to execute.",
		}, false
	}

	res := s.gmail.UnsubscribeSingle(ctx, domain, link)
	return res, !res.Success
}

func (s *Server) toolTrashBySender(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Senders []string `json:"senders"`
		DryRun  *bool    `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	senders, err := validateSenders(args.Senders)
	if err != nil {
		return toolError(err.Error())
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run":      true,
			"action":       "trash_by_sender",
			"senders":      senders,
			"sender_count": len(senders),
			"message":      "Dry run: no emails were moved to Trash. Re-run with dry_run=false to execute.",
		}, false
	}

	s.gmail.DeleteEmailsBulkBackground(ctx, senders)
	status := s.state.GetDeleteBulkStatus()
	hasErr := status.Error != nil && *status.Error != ""
	return status, hasErr
}

func (s *Server) toolArchiveBySender(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Senders []string `json:"senders"`
		DryRun  *bool    `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	senders, err := validateSenders(args.Senders)
	if err != nil {
		return toolError(err.Error())
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run":      true,
			"action":       "archive_by_sender",
			"senders":      senders,
			"sender_count": len(senders),
			"message":      "Dry run: no emails were archived. Re-run with dry_run=false to execute.",
		}, false
	}

	s.gmail.ArchiveEmailsBackground(ctx, senders)
	status := s.state.GetArchiveStatus()
	hasErr := status.Error != nil && *status.Error != ""
	return status, hasErr
}

func (s *Server) toolMarkAsRead(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Count   *int            `json:"count"`
		Filters *models.Filters `json:"filters"`
		DryRun  *bool           `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	count := 100
	if args.Count != nil {
		count = *args.Count
	}
	if count < 0 || count > 100000 {
		return toolError("count must be between 0 and 100000")
	}
	if err := validateFilters(args.Filters); err != nil {
		return toolError(err.Error())
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run": true,
			"action":  "mark_as_read",
			"count":   count,
			"filters": args.Filters,
			"query":   gmail.BuildGmailQuery(args.Filters),
			"message": "Dry run: no emails were marked as read. Re-run with dry_run=false to execute.",
		}, false
	}

	s.gmail.MarkEmailsAsRead(ctx, count, args.Filters)
	status := s.state.GetMarkReadStatus()
	hasErr := status.Error != nil && *status.Error != ""
	return status, hasErr
}

func (s *Server) toolMarkImportant(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Senders   []string `json:"senders"`
		Important *bool    `json:"important"`
		DryRun    *bool    `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	senders, err := validateSenders(args.Senders)
	if err != nil {
		return toolError(err.Error())
	}

	important := true
	if args.Important != nil {
		important = *args.Important
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run":      true,
			"action":       "mark_important",
			"senders":      senders,
			"sender_count": len(senders),
			"important":    important,
			"message":      "Dry run: no emails were updated. Re-run with dry_run=false to execute.",
		}, false
	}

	s.gmail.MarkImportantBackground(ctx, senders, important)
	status := s.state.GetImportantStatus()
	hasErr := status.Error != nil && *status.Error != ""
	return status, hasErr
}

func (s *Server) toolApplyLabel(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		LabelID string   `json:"label_id"`
		Senders []string `json:"senders"`
		DryRun  *bool    `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	labelID := strings.TrimSpace(args.LabelID)
	if labelID == "" {
		return toolError("label_id is required")
	}
	senders, err := validateSenders(args.Senders)
	if err != nil {
		return toolError(err.Error())
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run":      true,
			"action":       "apply_label",
			"label_id":     labelID,
			"senders":      senders,
			"sender_count": len(senders),
			"message":      "Dry run: no labels were applied. Re-run with dry_run=false to execute.",
		}, false
	}

	s.gmail.ApplyLabelToSendersBackground(ctx, labelID, senders)
	status := s.state.GetLabelOperationStatus()
	hasErr := status.Error != nil && *status.Error != ""
	return status, hasErr
}

func (s *Server) toolRemoveLabel(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		LabelID string   `json:"label_id"`
		Senders []string `json:"senders"`
		DryRun  *bool    `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	labelID := strings.TrimSpace(args.LabelID)
	if labelID == "" {
		return toolError("label_id is required")
	}
	senders, err := validateSenders(args.Senders)
	if err != nil {
		return toolError(err.Error())
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run":      true,
			"action":       "remove_label",
			"label_id":     labelID,
			"senders":      senders,
			"sender_count": len(senders),
			"message":      "Dry run: no labels were removed. Re-run with dry_run=false to execute.",
		}, false
	}

	s.gmail.RemoveLabelFromSendersBackground(ctx, labelID, senders)
	status := s.state.GetLabelOperationStatus()
	hasErr := status.Error != nil && *status.Error != ""
	return status, hasErr
}

func (s *Server) toolCreateLabel(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		Name   string `json:"name"`
		DryRun *bool  `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	name := strings.TrimSpace(args.Name)
	nameLen := utf8.RuneCountInString(name)
	if nameLen < 1 || nameLen > 100 {
		return toolError("name must be between 1 and 100 characters")
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run": true,
			"action":  "create_label",
			"name":    name,
			"message": "Dry run: no label was created. Re-run with dry_run=false to execute.",
		}, false
	}

	res := s.gmail.CreateLabel(ctx, name)
	hasErr := !res.Success || (res.Error != nil && *res.Error != "")
	return res, hasErr
}

func (s *Server) toolDeleteLabel(ctx context.Context, raw json.RawMessage) (any, bool) {
	var args struct {
		LabelID string `json:"label_id"`
		DryRun  *bool  `json:"dry_run"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return toolError(err.Error())
	}

	labelID := strings.TrimSpace(args.LabelID)
	if labelID == "" {
		return toolError("label_id is required")
	}

	if isDryRun(args.DryRun) {
		return map[string]any{
			"dry_run":  true,
			"action":   "delete_label",
			"label_id": labelID,
			"message":  "Dry run: no label was deleted. Re-run with dry_run=false to execute.",
		}, false
	}

	res := s.gmail.DeleteLabel(ctx, labelID)
	hasErr := !res.Success || (res.Error != nil && *res.Error != "")
	return res, hasErr
}

// --- Helpers & Schemas ---

func decodeArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func isDryRun(p *bool) bool {
	if p == nil {
		return true
	}
	return *p
}

func toolError(msg string) (any, bool) {
	return map[string]any{"error": msg}, true
}

func validateSenders(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("senders must be a non-empty list of email addresses or domains")
	}
	if len(raw) > maxSendersPerRequest {
		return nil, fmt.Errorf("too many senders: maximum is %d per request", maxSendersPerRequest)
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil, fmt.Errorf("sender entry must not be empty")
		}
		if len(trimmed) > maxSenderLen {
			return nil, fmt.Errorf("sender value exceeds maximum length of %d characters", maxSenderLen)
		}
		if !gmail.ValidateSender(trimmed) {
			return nil, fmt.Errorf("invalid sender format %q: must be a valid email address or domain", trimmed)
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func validateFilters(f *models.Filters) error {
	if f == nil {
		return nil
	}
	if err := f.NormalizeAndValidate(); err != nil {
		return err
	}
	if f.Sender != nil {
		if len(*f.Sender) > maxSenderLen {
			return fmt.Errorf("filters.sender exceeds maximum length of %d characters", maxSenderLen)
		}
		if !gmail.ValidateSender(*f.Sender) {
			return fmt.Errorf("invalid filters.sender %q: must be a valid email address or domain", *f.Sender)
		}
	}
	return nil
}

func dryRunSchema() map[string]any {
	return map[string]any{
		"type":        "boolean",
		"description": "When true (default), validates inputs and returns a preview without modifying Gmail. Pass false to execute.",
		"default":     true,
	}
}

func sendersSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "List of valid email addresses or domains (1..500 entries, max 320 chars each).",
		"items": map[string]any{
			"type": "string",
		},
		"minItems": 1,
		"maxItems": maxSendersPerRequest,
	}
}

func filtersSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Optional Gmail search filters.",
		"properties": map[string]any{
			"older_than": map[string]any{
				"type":        "string",
				"description": "Match messages older than N days, e.g. '30d'.",
			},
			"after_date": map[string]any{
				"type":        "string",
				"description": "Match messages after date in YYYY/MM/DD format.",
			},
			"before_date": map[string]any{
				"type":        "string",
				"description": "Match messages before date in YYYY/MM/DD format.",
			},
			"larger_than": map[string]any{
				"type":        "string",
				"description": "Match messages larger than size, e.g. '5M', '500K', '1G'.",
			},
			"category": map[string]any{
				"type":        "string",
				"description": "Gmail category filter.",
				"enum":        []string{"primary", "social", "promotions", "updates", "forums"},
			},
			"sender": map[string]any{
				"type":        "string",
				"description": "Filter by sender email address or domain.",
			},
			"label": map[string]any{
				"type":        "string",
				"description": "Filter by Gmail label name.",
			},
		},
	}
}
