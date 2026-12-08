package gmail

import (
	"context"
	"fmt"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

// MarkImportantBackground marks or unmarks emails from the specified senders as important.
func (s *Service) MarkImportantBackground(ctx context.Context, senders []string, important bool) {
	s.State.ResetImportant()

	if len(senders) == 0 {
		s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
			st.Done = true
			st.Error = models.StrPtr("No senders specified")
		})
		return
	}

	action := "Marking"
	if !important {
		action = "Unmarking"
	}

	s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
		st.TotalSenders = len(senders)
		st.Message = fmt.Sprintf("%s as important...", action)
	})

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
			st.Error = models.StrPtr(errMsg)
			st.Done = true
		})
		return
	}

	totalAffected := 0
	const batchSize = 100

	for i, sender := range senders {
		if ctx.Err() != nil {
			s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
				st.Done = true
				st.Error = models.StrPtr("Operation cancelled")
				st.Message = "Operation cancelled"
			})
			return
		}
		s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
			st.CurrentSender = i + 1
			st.Message = fmt.Sprintf("%s emails from %s...", action, sender)
			st.Progress = (i * 100) / len(senders)
		})

		query, err := BuildSenderQuery(sender)
		if err != nil {
			s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
				st.Error = models.StrPtr(err.Error())
				st.Done = true
				st.Message = fmt.Sprintf("Error: %s", err.Error())
			})
			return
		}
		var messageIDs []string
		pageToken := ""

		for {
			if ctx.Err() != nil {
				s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
					st.Done = true
					st.Error = models.StrPtr("Operation cancelled")
					st.Message = "Operation cancelled"
				})
				return
			}
			ids, nextToken, _, err := client.ListMessages(ctx, query, 500, pageToken)
			if err != nil {
				s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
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
				s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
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

			var addLabels, removeLabels []string
			if important {
				addLabels = []string{"IMPORTANT"}
			} else {
				removeLabels = []string{"IMPORTANT"}
			}

			if err := client.BatchModifyMessages(ctx, chunk, addLabels, removeLabels); err != nil {
				s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
					st.Error = models.StrPtr(err.Error())
					st.Done = true
					st.Message = fmt.Sprintf("Error: %s", err.Error())
				})
				return
			}
			totalAffected += len(chunk)

			if totalAffected > 0 && totalAffected%500 == 0 {
				s.sleep(500 * time.Millisecond)
			}
		}
	}

	actionDone := "marked as important"
	if !important {
		actionDone = "unmarked as important"
	}

	s.State.UpdateImportantStatus(func(st *models.ImportantStatus) {
		st.Progress = 100
		st.Done = true
		st.AffectedCount = totalAffected
		st.Message = fmt.Sprintf("%d emails %s", totalAffected, actionDone)
	})
}
