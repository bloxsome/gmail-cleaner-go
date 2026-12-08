package gmail

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

// GetLabels returns all Gmail labels separated into system_labels and case-insensitively sorted user_labels.
func (s *Service) GetLabels(ctx context.Context) models.LabelsListResult {
	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		return models.LabelsListResult{
			Success: false,
			Labels:  []models.LabelInfo{},
			Error:   models.StrPtr(errMsg),
		}
	}

	labels, err := client.ListLabels(ctx)
	if err != nil {
		return models.LabelsListResult{
			Success: false,
			Labels:  []models.LabelInfo{},
			Error:   models.StrPtr(err.Error()),
		}
	}

	systemLabels := []models.LabelInfo{}
	userLabels := []models.LabelInfo{}

	for _, lbl := range labels {
		if lbl == nil {
			continue
		}
		lblType := lbl.Type
		if lblType == "" {
			lblType = "user"
		}
		info := models.LabelInfo{
			ID:   lbl.Id,
			Name: lbl.Name,
			Type: lblType,
		}
		if lblType == "system" {
			systemLabels = append(systemLabels, info)
		} else {
			userLabels = append(userLabels, info)
		}
	}

	sort.Slice(userLabels, func(i, j int) bool {
		li := strings.ToLower(userLabels[i].Name)
		lj := strings.ToLower(userLabels[j].Name)
		if li != lj {
			return li < lj
		}
		return userLabels[i].Name < userLabels[j].Name
	})

	return models.LabelsListResult{
		Success:      true,
		SystemLabels: systemLabels,
		UserLabels:   userLabels,
		Error:        nil,
	}
}

// CreateLabel creates a new Gmail label, mapping duplicate-name errors to a friendly message.
func (s *Service) CreateLabel(ctx context.Context, name string) models.CreateLabelResult {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return models.CreateLabelResult{
			Success: false,
			Label:   nil,
			Error:   models.StrPtr("Label name is required"),
		}
	}

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		return models.CreateLabelResult{
			Success: false,
			Label:   nil,
			Error:   models.StrPtr(errMsg),
		}
	}

	res, err := client.CreateLabel(ctx, trimmed)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "Label name exists") || strings.Contains(strings.ToLower(msg), "already exists") {
			return models.CreateLabelResult{
				Success: false,
				Label:   nil,
				Error:   models.StrPtr("A label with this name already exists"),
			}
		}
		return models.CreateLabelResult{
			Success: false,
			Label:   nil,
			Error:   models.StrPtr(msg),
		}
	}

	lblType := res.Type
	if lblType == "" {
		lblType = "user"
	}

	return models.CreateLabelResult{
		Success: true,
		Label: &models.LabelInfo{
			ID:   res.Id,
			Name: res.Name,
			Type: lblType,
		},
		Error: nil,
	}
}

// DeleteLabel deletes a Gmail label, mapping Not Found and system-label errors.
func (s *Service) DeleteLabel(ctx context.Context, labelID string) models.DeleteLabelResult {
	if labelID == "" {
		return models.DeleteLabelResult{
			Success: false,
			Error:   models.StrPtr("Label ID is required"),
		}
	}

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		return models.DeleteLabelResult{
			Success: false,
			Error:   models.StrPtr(errMsg),
		}
	}

	if err := client.DeleteLabel(ctx, labelID); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "Not Found") {
			return models.DeleteLabelResult{
				Success: false,
				Error:   models.StrPtr("Label not found"),
			}
		}
		if strings.Contains(msg, "Cannot delete") || strings.Contains(strings.ToLower(msg), "system label") {
			return models.DeleteLabelResult{
				Success: false,
				Error:   models.StrPtr("Cannot delete system labels"),
			}
		}
		return models.DeleteLabelResult{
			Success: false,
			Error:   models.StrPtr(msg),
		}
	}

	return models.DeleteLabelResult{
		Success: true,
		Error:   nil,
	}
}

type labelOpConfig struct {
	addLabel        bool
	findingMessage  string
	applyingFmt     string
	noEmailsMessage string
	progressFmt     string
	successFmt      string
	errorFmt        string
}

func (s *Service) applyLabelOperationBackground(ctx context.Context, labelID string, senders []string, cfg labelOpConfig) {
	s.State.ResetLabelOperation()

	if strings.TrimSpace(labelID) == "" {
		s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
			st.Done = true
			st.Error = models.StrPtr("Label ID is required")
		})
		return
	}

	if len(senders) == 0 {
		s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
			st.Done = true
			st.Error = models.StrPtr("No senders specified")
		})
		return
	}

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
			st.Done = true
			st.Error = models.StrPtr(errMsg)
		})
		return
	}

	totalSenders := len(senders)
	s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
		st.TotalSenders = totalSenders
		st.Message = cfg.findingMessage
	})

	labelName := ""
	if !cfg.addLabel {
		lbl, err := client.GetLabel(ctx, labelID)
		if err != nil {
			s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
				st.Done = true
				st.Error = models.StrPtr(fmt.Sprintf("Failed to fetch label: %s", err.Error()))
			})
			return
		}
		if lbl == nil || lbl.Name == "" {
			s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
				st.Done = true
				st.Error = models.StrPtr("Could not get label name")
			})
			return
		}
		labelName = lbl.Name
	}

	// Phase 1: Collect all message IDs (0-40%).
	var allMessageIDs []string
	var errs []string

	for i, sender := range senders {
		if ctx.Err() != nil {
			s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
				st.Done = true
				st.Error = models.StrPtr("Operation cancelled")
				st.Message = "Operation cancelled"
			})
			return
		}
		s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
			st.CurrentSender = i + 1
			st.Progress = (i * 40) / totalSenders
			st.Message = fmt.Sprintf("Finding emails from %s...", sender)
		})

		query, err := BuildSenderQuery(sender)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s", sender, err.Error()))
			continue
		}
		if !cfg.addLabel {
			query = fmt.Sprintf("%s label:%s", query, quoteGmailValue(labelName))
		}

		pageToken := ""
		for {
			if ctx.Err() != nil {
				s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
					st.Done = true
					st.Error = models.StrPtr("Operation cancelled")
					st.Message = "Operation cancelled"
				})
				return
			}
			ids, nextToken, _, err := client.ListMessages(ctx, query, 500, pageToken)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %s", sender, err.Error()))
				break
			}
			allMessageIDs = append(allMessageIDs, ids...)
			pageToken = nextToken
			if pageToken == "" {
				break
			}
		}
	}

	if len(allMessageIDs) == 0 {
		s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
			st.Progress = 100
			st.Done = true
			st.Message = cfg.noEmailsMessage
		})
		return
	}

	// Phase 2: Batch modify in chunks of 1000 (40-100%).
	totalEmails := len(allMessageIDs)
	s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
		st.Message = fmt.Sprintf(cfg.applyingFmt, totalEmails)
	})

	const batchSize = 1000
	affected := 0

	var addLabels, removeLabels []string
	if cfg.addLabel {
		addLabels = []string{labelID}
	} else {
		removeLabels = []string{labelID}
	}

	for i := 0; i < totalEmails; i += batchSize {
		end := i + batchSize
		if end > totalEmails {
			end = totalEmails
		}
		chunk := allMessageIDs[i:end]

		if err := client.BatchModifyMessages(ctx, chunk, addLabels, removeLabels); err != nil {
			errs = append(errs, fmt.Sprintf("Batch operation error: %s", err.Error()))
			break
		}

		affected += len(chunk)
		s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
			st.AffectedCount = affected
			st.Progress = 40 + (affected*60)/totalEmails
			st.Message = fmt.Sprintf(cfg.progressFmt, affected, totalEmails)
		})
	}

	s.State.UpdateLabelOperationStatus(func(st *models.LabelOperationStatus) {
		st.Progress = 100
		st.Done = true
		st.AffectedCount = affected
		if len(errs) > 0 {
			limitErrs := errs
			if len(limitErrs) > 3 {
				limitErrs = limitErrs[:3]
			}
			st.Error = models.StrPtr("Some errors: " + strings.Join(limitErrs, "; "))
			st.Message = fmt.Sprintf(cfg.errorFmt, affected)
		} else {
			st.Message = fmt.Sprintf(cfg.successFmt, affected)
		}
	})
}

// ApplyLabelToSendersBackground applies a label to all emails from the specified senders.
func (s *Service) ApplyLabelToSendersBackground(ctx context.Context, labelID string, senders []string) {
	s.applyLabelOperationBackground(ctx, labelID, senders, labelOpConfig{
		addLabel:        true,
		findingMessage:  "Finding emails to label...",
		applyingFmt:     "Applying label to %d emails...",
		noEmailsMessage: "No emails found to label",
		progressFmt:     "Labeled %d/%d emails...",
		successFmt:      "Successfully labeled %d emails",
		errorFmt:        "Labeled %d emails with some errors",
	})
}

// RemoveLabelFromSendersBackground removes a label from all emails from the specified senders.
func (s *Service) RemoveLabelFromSendersBackground(ctx context.Context, labelID string, senders []string) {
	s.applyLabelOperationBackground(ctx, labelID, senders, labelOpConfig{
		addLabel:        false,
		findingMessage:  "Finding emails to unlabel...",
		applyingFmt:     "Removing label from %d emails...",
		noEmailsMessage: "No emails found with this label",
		progressFmt:     "Unlabeled %d/%d emails...",
		successFmt:      "Successfully removed label from %d emails",
		errorFmt:        "Unlabeled %d emails with some errors",
	})
}
