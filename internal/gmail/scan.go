package gmail

import (
	"context"
	"fmt"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

// ScanEmails scans up to limit messages matching filters for unsubscribe links,
// grouping results by sender domain and updating AppState progress along the way.
func (s *Service) ScanEmails(ctx context.Context, limit int, filters *models.Filters) {
	if limit <= 0 {
		s.State.ResetScan()
		s.State.UpdateScanStatus(func(st *models.ScanStatus) {
			st.Error = models.StrPtr("Limit must be greater than 0")
			st.Done = true
		})
		return
	}

	s.State.ResetScan()
	s.State.UpdateScanStatus(func(st *models.ScanStatus) {
		st.Message = "Connecting to Gmail..."
	})

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateScanStatus(func(st *models.ScanStatus) {
			st.Error = models.StrPtr(errMsg)
			st.Done = true
		})
		return
	}

	s.State.UpdateScanStatus(func(st *models.ScanStatus) {
		st.Message = "Fetching email list..."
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
			s.State.UpdateScanStatus(func(st *models.ScanStatus) {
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

	if len(messageIDs) == 0 {
		s.State.UpdateScanStatus(func(st *models.ScanStatus) {
			st.Message = "No emails found"
			st.Done = true
		})
		return
	}

	total := len(messageIDs)
	s.State.UpdateScanStatus(func(st *models.ScanStatus) {
		st.Message = fmt.Sprintf("Found %d emails. Scanning...", total)
	})

	unsubscribeData := make(map[string]*models.ScanResult)
	metadataHeaders := []string{"From", "Subject", "Date", "List-Unsubscribe", "List-Unsubscribe-Post"}
	const batchSize = 100
	processed := 0

	for i := 0; i < total; i += batchSize {
		end := i + batchSize
		if end > total {
			end = total
		}
		batchIDs := messageIDs[i:end]

		msgs := client.BatchGetMessagesMetadata(ctx, batchIDs, metadataHeaders)
		for _, msg := range msgs {
			processed++
			if msg == nil || msg.Payload == nil {
				continue
			}

			headers := msg.Payload.Headers
			unsubLink, unsubType := GetUnsubscribeFromHeaders(headers)
			if unsubLink == nil {
				continue
			}

			senderName, senderEmail := GetSenderInfo(headers)
			subject := GetSubject(headers)
			domain := senderEmail
			if idx := strings.LastIndex(senderEmail, "@"); idx >= 0 {
				domain = senderEmail[idx+1:]
			}

			entry, ok := unsubscribeData[domain]
			if !ok {
				entry = &models.ScanResult{
					Domain:   domain,
					Subjects: []string{},
				}
				unsubscribeData[domain] = entry
			}

			entry.Link = unsubLink
			entry.Count++
			entry.Type = unsubType
			entry.Sender = senderName
			entry.Email = senderEmail
			if len(entry.Subjects) < 3 {
				entry.Subjects = append(entry.Subjects, subject)
			}

			if emailDate := getHeaderValue(headers, "Date"); emailDate != "" {
				updateDateRange(entry, emailDate)
			}
		}

		progress := (i + len(batchIDs)) * 100 / total
		foundCount := len(unsubscribeData)
		s.State.UpdateScanStatus(func(st *models.ScanStatus) {
			st.Progress = progress
			st.Message = fmt.Sprintf("Scanned %d/%d emails (%d found)", processed, total, foundCount)
		})

		if (i/batchSize+1)%5 == 0 {
			s.sleep(300 * time.Millisecond)
		}
	}

	results := make([]models.ScanResult, 0, len(unsubscribeData))
	for _, v := range unsubscribeData {
		results = append(results, *v)
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Count != results[j].Count {
			return results[i].Count > results[j].Count
		}
		return results[i].Domain < results[j].Domain
	})

	s.State.SetScanResults(results)
	s.State.UpdateScanStatus(func(st *models.ScanStatus) {
		st.Message = fmt.Sprintf("Found %d subscriptions", len(results))
		st.Done = true
	})
}

func updateDateRange(entry *models.ScanResult, emailDate string) {
	msgTime, msgErr := mail.ParseDate(emailDate)

	if entry.FirstDate == nil {
		entry.FirstDate = models.StrPtr(emailDate)
	} else {
		firstTime, firstErr := mail.ParseDate(*entry.FirstDate)
		if msgErr == nil && firstErr == nil {
			if msgTime.Before(firstTime) {
				entry.FirstDate = models.StrPtr(emailDate)
			}
		} else if emailDate < *entry.FirstDate {
			entry.FirstDate = models.StrPtr(emailDate)
		}
	}

	if entry.LastDate == nil {
		entry.LastDate = models.StrPtr(emailDate)
	} else {
		lastTime, lastErr := mail.ParseDate(*entry.LastDate)
		if msgErr == nil && lastErr == nil {
			if msgTime.After(lastTime) {
				entry.LastDate = models.StrPtr(emailDate)
			}
		} else if emailDate > *entry.LastDate {
			entry.LastDate = models.StrPtr(emailDate)
		}
	}
}
