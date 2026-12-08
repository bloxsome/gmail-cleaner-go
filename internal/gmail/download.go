package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"strings"
	"time"

	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

const (
	maxSnippetRunes = 100
	maxBodyRunes    = 50000
)

// DownloadEmailsBackground fetches full email content for previously scanned senders
// and stores a CSV export in AppState.DownloadStatus.CSVData.
func (s *Service) DownloadEmailsBackground(ctx context.Context, senders []string) {
	s.State.ResetDownload()

	if len(senders) == 0 {
		s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
			st.Done = true
			st.Error = models.StrPtr("No senders specified")
		})
		return
	}

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
			st.Done = true
			st.Error = models.StrPtr(errMsg)
		})
		return
	}

	s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
		st.Message = "Collecting emails from scan results..."
	})

	scanResults := s.State.GetDeleteScanResults()
	var allMessageIDs []string
	for _, sender := range senders {
		for _, res := range scanResults {
			if res.Email == sender {
				allMessageIDs = append(allMessageIDs, res.MessageIDs...)
				break
			}
		}
	}

	if len(allMessageIDs) == 0 {
		s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
			st.Progress = 100
			st.Done = true
			st.Error = models.StrPtr("No emails found in scan results")
		})
		return
	}

	totalEmails := len(allMessageIDs)
	s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
		st.TotalEmails = totalEmails
		st.Message = fmt.Sprintf("Fetching %d emails...", totalEmails)
	})

	const batchSize = 50
	rows := make([][]string, 0, totalEmails)
	fetched := 0

	for i := 0; i < totalEmails; i += batchSize {
		end := i + batchSize
		if end > totalEmails {
			end = totalEmails
		}
		batchIDs := allMessageIDs[i:end]

		msgs := client.BatchGetMessagesFull(ctx, batchIDs)
		for _, msg := range msgs {
			if msg == nil {
				continue
			}

			var headers []*gmailv1.MessagePartHeader
			if msg.Payload != nil {
				headers = msg.Payload.Headers
			}

			fromVal := getHeaderValue(headers, "From")
			subjectVal := getHeaderValue(headers, "Subject")
			dateVal := getHeaderValue(headers, "Date")
			labelsVal := strings.Join(msg.LabelIds, ", ")
			snippetVal := truncateRunes(msg.Snippet, maxSnippetRunes)
			bodyVal := truncateRunes(extractEmailBody(msg.Payload), maxBodyRunes)

			rows = append(rows, []string{
				sanitizeCSVCell(msg.Id),
				sanitizeCSVCell(msg.ThreadId),
				sanitizeCSVCell(fromVal),
				sanitizeCSVCell(subjectVal),
				sanitizeCSVCell(dateVal),
				sanitizeCSVCell(labelsVal),
				sanitizeCSVCell(snippetVal),
				sanitizeCSVCell(bodyVal),
			})
		}

		fetched += len(batchIDs)
		s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
			st.FetchedCount = fetched
			st.Progress = (fetched * 95) / totalEmails
			st.Message = fmt.Sprintf("Fetched %d/%d emails...", fetched, totalEmails)
		})

		if (i/batchSize+1)%5 == 0 {
			s.sleep(300 * time.Millisecond)
		}
	}

	s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
		st.Progress = 98
		st.Message = "Generating CSV..."
	})

	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	if err := writer.Write([]string{
		"message_id",
		"thread_id",
		"from",
		"subject",
		"date",
		"labels",
		"snippet",
		"body",
	}); err != nil {
		s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
			st.Done = true
			st.Error = models.StrPtr(fmt.Sprintf("Error generating CSV: %s", err.Error()))
		})
		return
	}

	for _, row := range rows {
		if err := writer.Write(row); err != nil {
			s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
				st.Done = true
				st.Error = models.StrPtr(fmt.Sprintf("Error generating CSV: %s", err.Error()))
			})
			return
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
			st.Done = true
			st.Error = models.StrPtr(fmt.Sprintf("Error generating CSV: %s", err.Error()))
		})
		return
	}

	csvContent := buf.String()
	s.State.UpdateDownloadStatus(func(st *models.DownloadStatus) {
		st.CSVData = models.StrPtr(csvContent)
		st.Progress = 100
		st.Done = true
		st.Message = fmt.Sprintf("Ready to download %d emails", len(rows))
	})
}

func decodeBase64URL(data string) string {
	if data == "" {
		return ""
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(data, "="))
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(data)
		if err != nil {
			return ""
		}
	}
	return string(decoded)
}

func extractEmailBody(payload *gmailv1.MessagePart) string {
	if payload == nil {
		return ""
	}

	if payload.Body != nil && payload.Body.Data != "" {
		return strings.TrimSpace(decodeBase64URL(payload.Body.Data))
	}

	var body string
	for _, part := range payload.Parts {
		if part == nil {
			continue
		}
		switch part.MimeType {
		case "text/plain":
			if part.Body != nil && part.Body.Data != "" {
				body = decodeBase64URL(part.Body.Data)
				return strings.TrimSpace(body)
			}
		case "text/html":
			if body == "" && part.Body != nil && part.Body.Data != "" {
				body = decodeBase64URL(part.Body.Data)
			}
		default:
			if len(part.Parts) > 0 {
				nested := extractEmailBody(part)
				if nested != "" {
					return strings.TrimSpace(nested)
				}
			}
		}
	}

	return strings.TrimSpace(body)
}

func truncateRunes(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}

// sanitizeCSVCell neutralizes spreadsheet formula injection (CSV/DDE injection)
// by prefixing cells whose first non-whitespace character (or first byte) could
// be evaluated as a formula in spreadsheet applications.
func sanitizeCSVCell(s string) string {
	if s == "" {
		return s
	}
	first := s[0]
	if first == '=' || first == '+' || first == '-' || first == '@' || first == '\t' || first == '\r' {
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed != "" {
		c := trimmed[0]
		if c == '=' || c == '+' || c == '-' || c == '@' {
			return "'" + s
		}
	}
	return s
}
