package gmail

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

// ScanSendersForDelete scans up to limit messages matching filters and groups them by sender email.
func (s *Service) ScanSendersForDelete(ctx context.Context, limit int, filters *models.Filters) {
	if limit <= 0 {
		s.State.ResetDeleteScan()
		s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
			st.Error = models.StrPtr("Limit must be greater than 0")
			st.Done = true
		})
		return
	}

	s.State.ResetDeleteScan()
	s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
		st.Message = "Connecting to Gmail..."
	})

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
			st.Error = models.StrPtr(errMsg)
			st.Done = true
		})
		return
	}

	s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
		st.Message = "Fetching emails..."
	})

	query := BuildGmailQuery(filters)
	var messageIDs []string
	pageToken := ""

	for len(messageIDs) < limit {
		maxResults := int64(limit - len(messageIDs))
		if maxResults > 500 {
			maxResults = 500
		}

		ids, nextToken, _, err := client.ListMessages(ctx, query, maxResults, pageToken)
		if err != nil {
			s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
				st.Error = models.StrPtr(err.Error())
				st.Done = true
			})
			return
		}

		messageIDs = append(messageIDs, ids...)
		pageToken = nextToken
		if pageToken == "" {
			break
		}
	}

	if len(messageIDs) > limit {
		messageIDs = messageIDs[:limit]
	}

	total := len(messageIDs)
	if total == 0 {
		s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
			st.Message = "No emails found"
			st.Done = true
		})
		return
	}

	s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
		st.Message = fmt.Sprintf("Scanning %d emails...", total)
	})

	senderCounts := make(map[string]*models.DeleteScanResult)
	senderLabels := make(map[string]map[string]struct{})
	const batchSize = 100
	processed := 0
	fetchedBatches := 0

	for i := 0; i < total; i += batchSize {
		if ctx.Err() != nil {
			s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
				st.Done = true
				st.Error = models.StrPtr("Operation cancelled")
				st.Message = "Operation cancelled"
			})
			return
		}
		end := i + batchSize
		if end > total {
			end = total
		}
		batchIDs := messageIDs[i:end]

		msgs, hitAPI := s.fetchMessagesMetadataCached(ctx, client, batchIDs)
		if hitAPI {
			fetchedBatches++
		}
		for _, msg := range msgs {
			processed++
			if msg == nil || msg.Payload == nil {
				continue
			}

			headers := msg.Payload.Headers
			senderName, senderEmail := GetSenderInfo(headers)
			if senderEmail == "" {
				continue
			}

			subject := GetSubject(headers)
			emailDate := getHeaderValue(headers, "Date")

			entry, ok := senderCounts[senderEmail]
			if !ok {
				entry = &models.DeleteScanResult{
					Email:      senderEmail,
					Subjects:   []string{},
					MessageIDs: []string{},
				}
				senderCounts[senderEmail] = entry
			}

			entry.Count++
			entry.Sender = senderName
			entry.Email = senderEmail
			entry.MessageIDs = append(entry.MessageIDs, msg.Id)
			entry.TotalSize += msg.SizeEstimate
			addLabelsToSet(senderLabels, senderEmail, msg.LabelIds)
			if len(entry.Subjects) < 3 {
				entry.Subjects = append(entry.Subjects, subject)
			}

			if emailDate != "" {
				if entry.FirstDate == nil {
					entry.FirstDate = models.StrPtr(emailDate)
				}
				entry.LastDate = models.StrPtr(emailDate)
			}
		}

		progress := (i + len(batchIDs)) * 100 / total
		s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
			st.Progress = progress
			st.Message = fmt.Sprintf("Scanned %d/%d emails", processed, total)
		})

		if hitAPI && fetchedBatches%5 == 0 {
			s.sleep(300 * time.Millisecond)
		}
	}

	sortedSenders := make([]models.DeleteScanResult, 0, len(senderCounts))
	for senderEmail, v := range senderCounts {
		v.LabelIDs = sortedLabelsFromSet(senderLabels[senderEmail])
		sortedSenders = append(sortedSenders, *v)
	}
	sort.Slice(sortedSenders, func(i, j int) bool {
		if sortedSenders[i].Count != sortedSenders[j].Count {
			return sortedSenders[i].Count > sortedSenders[j].Count
		}
		return sortedSenders[i].Email < sortedSenders[j].Email
	})

	s.State.SetDeleteScanResults(sortedSenders)
	s.State.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
		st.Message = fmt.Sprintf("Found %d senders", len(sortedSenders))
		st.Done = true
	})
}

// DeleteEmailsBySender moves all emails from a single sender to Trash.
func (s *Service) DeleteEmailsBySender(ctx context.Context, sender string) models.DeleteEmailsResult {
	trimmed := strings.TrimSpace(sender)
	if trimmed == "" {
		return models.DeleteEmailsResult{
			Success: false,
			Message: "No sender specified",
		}
	}

	if !ValidateSender(trimmed) {
		return models.DeleteEmailsResult{
			Success: false,
			Message: "Invalid sender format. Must be a valid email address or domain.",
		}
	}

	var sizeFreed int64
	for _, r := range s.State.GetDeleteScanResults() {
		if r.Email == trimmed {
			sizeFreed = r.TotalSize
			break
		}
	}

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		return models.DeleteEmailsResult{
			Success: false,
			Message: errMsg,
		}
	}

	query, err := BuildSenderQuery(trimmed)
	if err != nil {
		return models.DeleteEmailsResult{
			Success: false,
			Message: "Invalid sender format. Must be a valid email address or domain.",
		}
	}
	var messageIDs []string
	pageToken := ""

	for {
		if ctx.Err() != nil {
			return models.DeleteEmailsResult{
				Success: false,
				Message: "Operation cancelled",
			}
		}
		ids, nextToken, _, err := client.ListMessages(ctx, query, 500, pageToken)
		if err != nil {
			return models.DeleteEmailsResult{
				Success: false,
				Message: err.Error(),
			}
		}
		messageIDs = append(messageIDs, ids...)
		pageToken = nextToken
		if pageToken == "" {
			break
		}
	}

	if len(messageIDs) == 0 {
		return models.DeleteEmailsResult{
			Success: true,
			Message: "No emails found",
		}
	}

	const batchSize = maxBatchModifySize
	deleted := 0
	for i := 0; i < len(messageIDs); i += batchSize {
		end := i + batchSize
		if end > len(messageIDs) {
			end = len(messageIDs)
		}
		chunk := messageIDs[i:end]
		if err := client.BatchModifyMessages(ctx, chunk, []string{"TRASH"}, nil); err != nil {
			return models.DeleteEmailsResult{
				Success: false,
				Message: err.Error(),
			}
		}
		deleted += len(chunk)
	}

	s.State.RemoveDeleteScanSenders([]string{trimmed})

	return models.DeleteEmailsResult{
		Success:   true,
		Deleted:   deleted,
		SizeFreed: sizeFreed,
		Message:   fmt.Sprintf("Moved %d emails to trash", deleted),
	}
}

// DeleteEmailsBulkBackground collects all message IDs for senders (Phase 1: 0-40%)
// and moves them to Trash in chunks of 1000 (Phase 2: 40-100%).
func (s *Service) DeleteEmailsBulkBackground(ctx context.Context, senders []string) {
	s.State.ResetDeleteBulk()

	if len(senders) == 0 {
		s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
			st.Done = true
			st.Error = models.StrPtr("No senders specified")
		})
		return
	}

	totalSenders := len(senders)
	s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
		st.TotalSenders = totalSenders
		st.Message = "Collecting emails to delete..."
	})

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
			st.Done = true
			st.Error = models.StrPtr(errMsg)
		})
		return
	}

	// Phase 1: Collect all message IDs (0-40%).
	var allMessageIDs []string
	var errs []string

	for i, sender := range senders {
		if ctx.Err() != nil {
			s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
				st.Done = true
				st.Error = models.StrPtr("Operation cancelled")
				st.Message = "Operation cancelled"
			})
			return
		}
		trimmed := strings.TrimSpace(sender)
		s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
			st.CurrentSender = i + 1
			st.Progress = (i * 40) / totalSenders
			st.Message = fmt.Sprintf("Finding emails from %s...", trimmed)
		})

		query, err := BuildSenderQuery(trimmed)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s", trimmed, err.Error()))
			continue
		}
		pageToken := ""
		for {
			if ctx.Err() != nil {
				s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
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
		s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
			st.Progress = 100
			st.Done = true
			st.Message = "No emails found to delete"
		})
		return
	}

	// Phase 2: Batch trash collected IDs in chunks of 1000 (40-100%).
	totalEmails := len(allMessageIDs)
	s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
		st.Message = fmt.Sprintf("Deleting %d emails...", totalEmails)
	})

	const batchSize = maxBatchModifySize
	deleted := 0
	for i := 0; i < totalEmails; i += batchSize {
		if ctx.Err() != nil {
			s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
				st.Done = true
				st.Error = models.StrPtr("Operation cancelled")
				st.Message = "Operation cancelled"
			})
			return
		}
		end := i + batchSize
		if end > totalEmails {
			end = totalEmails
		}
		chunk := allMessageIDs[i:end]
		if err := client.BatchModifyMessages(ctx, chunk, []string{"TRASH"}, nil); err != nil {
			errs = append(errs, fmt.Sprintf("Batch delete error: %s", err.Error()))
			break
		}
		deleted += len(chunk)
		s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
			st.DeletedCount = deleted
			st.Progress = 40 + (deleted*60)/totalEmails
			st.Message = fmt.Sprintf("Deleted %d/%d emails...", deleted, totalEmails)
		})
	}

	s.State.RemoveDeleteScanSenders(senders)

	s.State.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
		st.Progress = 100
		st.Done = true
		st.DeletedCount = deleted
		if len(errs) > 0 {
			limitErrs := errs
			if len(limitErrs) > 3 {
				limitErrs = limitErrs[:3]
			}
			st.Error = models.StrPtr("Some errors: " + strings.Join(limitErrs, "; "))
			st.Message = fmt.Sprintf("Deleted %d emails with some errors", deleted)
		} else {
			st.Message = fmt.Sprintf("Successfully deleted %d emails", deleted)
		}
	})
}
