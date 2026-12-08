package gmail

import (
	"context"
	"fmt"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

// ArchiveEmailsBackground archives inbox emails from the specified senders by removing the INBOX label.
func (s *Service) ArchiveEmailsBackground(ctx context.Context, senders []string) {
	s.State.ResetArchive()

	if len(senders) == 0 {
		s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
			st.Done = true
			st.Error = models.StrPtr("No senders specified")
		})
		return
	}

	s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
		st.TotalSenders = len(senders)
		st.Message = "Starting archive..."
	})

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
			st.Error = models.StrPtr(errMsg)
			st.Done = true
		})
		return
	}

	totalArchived := 0
	const batchSize = 100

	for i, sender := range senders {
		if ctx.Err() != nil {
			s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
				st.Done = true
				st.Error = models.StrPtr("Operation cancelled")
				st.Message = "Operation cancelled"
			})
			return
		}
		s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
			st.CurrentSender = i + 1
			st.Message = fmt.Sprintf("Archiving emails from %s...", sender)
			st.Progress = (i * 100) / len(senders)
		})

		fromQuery, err := BuildSenderQuery(sender)
		if err != nil {
			s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
				st.Error = models.StrPtr(err.Error())
				st.Done = true
				st.Message = fmt.Sprintf("Error: %s", err.Error())
			})
			return
		}
		query := fromQuery + " in:inbox"
		var messageIDs []string
		pageToken := ""

		for {
			if ctx.Err() != nil {
				s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
					st.Done = true
					st.Error = models.StrPtr("Operation cancelled")
					st.Message = "Operation cancelled"
				})
				return
			}
			ids, nextToken, _, err := client.ListMessages(ctx, query, 500, pageToken)
			if err != nil {
				s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
					st.Error = models.StrPtr(err.Error())
					st.Done = true
					st.Message = fmt.Sprintf("Error: %s", err.Error())
				})
				return
			}
			messageIDs = append(messageIDs, ids...)
			pageToken = nextToken
			if pageToken == "" {
				break
			}
		}

		if len(messageIDs) == 0 {
			continue
		}

		for j := 0; j < len(messageIDs); j += batchSize {
			if ctx.Err() != nil {
				s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
					st.Done = true
					st.Error = models.StrPtr("Operation cancelled")
					st.Message = "Operation cancelled"
				})
				return
			}
			end := j + batchSize
			if end > len(messageIDs) {
				end = len(messageIDs)
			}
			chunk := messageIDs[j:end]

			if err := client.BatchModifyMessages(ctx, chunk, nil, []string{"INBOX"}); err != nil {
				s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
					st.Error = models.StrPtr(err.Error())
					st.Done = true
					st.Message = fmt.Sprintf("Error: %s", err.Error())
				})
				return
			}
			totalArchived += len(chunk)

			if (j+batchSize)%500 == 0 {
				s.sleep(500 * time.Millisecond)
			}
		}
	}

	s.State.UpdateArchiveStatus(func(st *models.ArchiveStatus) {
		st.Progress = 100
		st.Done = true
		st.ArchivedCount = totalArchived
		st.Message = fmt.Sprintf("Archived %d emails from %d senders", totalArchived, len(senders))
	})
}
