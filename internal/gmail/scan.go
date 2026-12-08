package gmail

import (
	"context"
	"fmt"
	"net/mail"
	"sort"
	"strings"
	"time"

	gmailv1 "google.golang.org/api/gmail/v1"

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
	domainLabels := make(map[string]map[string]struct{})
	const batchSize = 100
	processed := 0
	fetchedBatches := 0

	for i := 0; i < total; i += batchSize {
		if ctx.Err() != nil {
			s.State.UpdateScanStatus(func(st *models.ScanStatus) {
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
			entry.TotalSize += msg.SizeEstimate
			addLabelsToSet(domainLabels, domain, msg.LabelIds)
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

		if hitAPI && fetchedBatches%5 == 0 {
			s.sleep(300 * time.Millisecond)
		}
	}

	results := make([]models.ScanResult, 0, len(unsubscribeData))
	for domain, v := range unsubscribeData {
		v.LabelIDs = sortedLabelsFromSet(domainLabels[domain])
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

var sharedMetadataHeaders = []string{"From", "Subject", "Date", "List-Unsubscribe", "List-Unsubscribe-Post"}

// fetchMessagesMetadataCached returns metadata for batchIDs in order, fetching only uncached IDs from Gmail.
func (s *Service) fetchMessagesMetadataCached(ctx context.Context, client Client, batchIDs []string) ([]*gmailv1.Message, bool) {
	cached, missing := s.State.GetCachedMessages(batchIDs)
	hitAPI := false
	if len(missing) > 0 {
		hitAPI = true
		fetched := client.BatchGetMessagesMetadata(ctx, missing, sharedMetadataHeaders)
		s.State.PutCachedMessages(fetched)
		for _, msg := range fetched {
			if msg != nil && msg.Id != "" {
				cached[msg.Id] = msg
			}
		}
	}

	out := make([]*gmailv1.Message, len(batchIDs))
	for i, id := range batchIDs {
		out[i] = cached[id]
	}
	return out, hitAPI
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

func addLabelsToSet(sets map[string]map[string]struct{}, key string, labelIDs []string) {
	if len(labelIDs) == 0 {
		return
	}
	set, ok := sets[key]
	if !ok {
		set = make(map[string]struct{}, len(labelIDs))
		sets[key] = set
	}
	for _, lid := range labelIDs {
		if lid != "" {
			set[lid] = struct{}{}
		}
	}
}

func sortedLabelsFromSet(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for lid := range set {
		out = append(out, lid)
	}
	sort.Strings(out)
	return out
}
