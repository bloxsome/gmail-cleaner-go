package gmail

import (
	"context"
	"fmt"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

// GetUnreadCount returns the estimated number of unread messages in the Inbox.
func (s *Service) GetUnreadCount(ctx context.Context) models.UnreadCountResult {
	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		return models.UnreadCountResult{Count: 0, Error: errMsg}
	}

	_, _, estimate, err := client.ListMessages(ctx, "is:unread in:inbox", 1, "")
	if err != nil {
		return models.UnreadCountResult{Count: 0, Error: err.Error()}
	}

	return models.UnreadCountResult{Count: int(estimate)}
}

// MarkEmailsAsRead marks unread emails matching filters as read.
// count == 0 marks all matching unread emails; count < 0 records an error.
func (s *Service) MarkEmailsAsRead(ctx context.Context, count int, filters *models.Filters) {
	if count < 0 {
		s.State.ResetMarkRead()
		s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
			st.Error = models.StrPtr("Count must be 0 or greater")
			st.Done = true
		})
		return
	}

	s.State.ResetMarkRead()
	s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
		st.Message = "Connecting to Gmail..."
	})

	client, errMsg := s.GetClient(ctx)
	if errMsg != "" {
		s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
			st.Error = models.StrPtr(errMsg)
			st.Done = true
		})
		return
	}

	s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
		st.Message = "Finding unread emails..."
	})

	query := "is:unread"
	if filterQuery := BuildGmailQuery(filters); filterQuery != "" {
		query = query + " " + filterQuery
	}

	markAll := count == 0
	const pageSize int64 = 500
	const batchSize = 100
	marked := 0
	remaining := count
	pageToken := ""

	for {
		ids, nextToken, _, err := client.ListMessages(ctx, query, pageSize, pageToken)
		if err != nil {
			s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
				st.Error = models.StrPtr(err.Error())
				st.Done = true
			})
			return
		}

		if len(ids) == 0 {
			break
		}

		if !markAll {
			if len(ids) > remaining {
				ids = ids[:remaining]
			}
			remaining -= len(ids)
		}

		for i := 0; i < len(ids); i += batchSize {
			end := i + batchSize
			if end > len(ids) {
				end = len(ids)
			}
			chunk := ids[i:end]

			if err := client.BatchModifyMessages(ctx, chunk, nil, []string{"UNREAD"}); err != nil {
				s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
					st.Error = models.StrPtr(err.Error())
					st.Done = true
				})
				return
			}

			marked += len(chunk)
			s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
				st.MarkedCount = marked
				st.Message = fmt.Sprintf("Marked %d as read...", marked)
			})
		}

		if !markAll && remaining <= 0 {
			break
		}

		pageToken = nextToken
		if pageToken == "" {
			break
		}
	}

	s.State.UpdateMarkReadStatus(func(st *models.MarkReadStatus) {
		st.Progress = 100
		st.Done = true
		if marked == 0 {
			st.Message = "No unread emails found"
		} else {
			st.Message = fmt.Sprintf("Done! Marked %d emails as read", marked)
		}
	})
}
