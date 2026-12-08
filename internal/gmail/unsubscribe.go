package gmail

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

const unsubscribeUserAgent = "Mozilla/5.0 (compatible; GmailUnsubscribe/1.0)"

// UnsubscribeSingle attempts to unsubscribe from a single sender by trying
// RFC 8058 one-click POST first and falling back to an HTTP GET request.
func (s *Service) UnsubscribeSingle(ctx context.Context, domain, link string) models.UnsubscribeResult {
	if link == "" {
		return models.UnsubscribeResult{
			Success: false,
			Message: "No unsubscribe link provided",
		}
	}

	if strings.HasPrefix(link, "mailto:") {
		return models.UnsubscribeResult{
			Success: false,
			Message: "Email-based unsubscribe - open in email client",
			Type:    "mailto",
		}
	}

	validLink, err := validateURLFunc(link)
	if err != nil {
		return models.UnsubscribeResult{
			Success: false,
			Message: fmt.Sprintf("Security Error: %s", err.Error()),
		}
	}

	httpClient := s.HTTPClient
	if httpClient == nil {
		httpClient = newSafeHTTPClient(10 * time.Second)
	}

	// Step 1: Try RFC 8058 One-Click POST.
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, validLink, strings.NewReader("List-Unsubscribe=One-Click"))
	if err == nil {
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("User-Agent", unsubscribeUserAgent)

		if resp, err := httpClient.Do(postReq); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			switch resp.StatusCode {
			case http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent:
				return models.UnsubscribeResult{
					Success: true,
					Message: "Unsubscribed successfully",
					Domain:  domain,
				}
			}
		}
	}

	// Step 2: Fallback to HTTP GET.
	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, validLink, nil)
	if err != nil {
		return models.UnsubscribeResult{
			Success: false,
			Message: fmt.Sprintf("Failed to unsubscribe: %v", err),
		}
	}
	getReq.Header.Set("User-Agent", unsubscribeUserAgent)

	resp, err := httpClient.Do(getReq)
	if err != nil {
		return models.UnsubscribeResult{
			Success: false,
			Message: fmt.Sprintf("Failed to unsubscribe: %v", err),
		}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent,
		http.StatusMovedPermanently, http.StatusFound:
		return models.UnsubscribeResult{
			Success: true,
			Message: "Unsubscribed (confirmation may be needed)",
			Domain:  domain,
		}
	default:
		return models.UnsubscribeResult{
			Success: false,
			Message: fmt.Sprintf("Server returned status %d", resp.StatusCode),
		}
	}
}
