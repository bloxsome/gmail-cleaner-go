package gmail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

var (
	httpsLinkRe    = regexp.MustCompile(`<(https?://[^>]+)>`)
	mailtoLinkRe   = regexp.MustCompile(`<(mailto:[^>]+)>`)
	fromHeaderRe   = regexp.MustCompile(`([^<]*)<([^>]+)>`)
	emailSenderRe  = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)
	domainSenderRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*\.[a-zA-Z]{2,}$`)

	// validateURLFunc is used internally by UnsubscribeSingle and can be
	// overridden in unit tests to allow httptest.Server loopback URLs.
	validateURLFunc = ValidateUnsafeURL
)

func isRestrictedIP(addr netip.Addr) bool {
	a := addr.Unmap()
	return a.IsPrivate() ||
		a.IsLoopback() ||
		a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() ||
		a.IsUnspecified()
}

// ValidateUnsafeURL validates that rawURL uses http or https, has a non-empty host,
// and resolves exclusively to non-restricted IP addresses to prevent SSRF.
func ValidateUnsafeURL(rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid URL format: %w", err)
	}

	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("invalid URL scheme. Only HTTP and HTTPS are allowed")
	}

	hostname := parsed.Hostname()
	if hostname == "" {
		return "", errors.New("invalid URL: no hostname found")
	}

	addrs, err := net.DefaultResolver.LookupNetIP(context.Background(), "ip", hostname)
	if err != nil {
		return "", fmt.Errorf("could not resolve hostname: %s", hostname)
	}
	if len(addrs) == 0 {
		return "", fmt.Errorf("could not resolve any valid IP addresses for hostname: %s", hostname)
	}

	for _, addr := range addrs {
		if isRestrictedIP(addr) {
			return "", fmt.Errorf("blocked restricted IP: %s", addr.Unmap().String())
		}
	}

	return rawURL, nil
}

// newSafeHTTPClient creates an *http.Client that validates resolved IPs at dial time
// (preventing DNS rebinding/TOCTOU) and re-validates redirect destinations.
func newSafeHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid address %q: %w", addr, err)
			}

			addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, fmt.Errorf("could not resolve hostname %s: %w", host, err)
			}
			if len(addrs) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for hostname %s", host)
			}

			for _, ip := range addrs {
				if isRestrictedIP(ip) {
					return nil, fmt.Errorf("blocked restricted IP: %s", ip.Unmap().String())
				}
			}

			var lastErr error
			for _, ip := range addrs {
				target := net.JoinHostPort(ip.Unmap().String(), port)
				conn, err := dialer.DialContext(ctx, network, target)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if _, err := ValidateUnsafeURL(req.URL.String()); err != nil {
				return fmt.Errorf("redirect blocked: %w", err)
			}
			return nil
		},
	}
}

// BuildGmailQuery builds a Gmail search query string from optional Filters.
func BuildGmailQuery(filters *models.Filters) string {
	if filters == nil {
		return ""
	}

	var parts []string

	hasAfter := filters.AfterDate != nil && *filters.AfterDate != ""
	hasBefore := filters.BeforeDate != nil && *filters.BeforeDate != ""

	if hasAfter {
		parts = append(parts, "after:"+*filters.AfterDate)
	}
	if hasBefore {
		parts = append(parts, "before:"+*filters.BeforeDate)
	}
	if !hasAfter && !hasBefore && filters.OlderThan != nil && *filters.OlderThan != "" {
		parts = append(parts, "older_than:"+*filters.OlderThan)
	}
	if filters.LargerThan != nil && *filters.LargerThan != "" {
		parts = append(parts, "larger:"+*filters.LargerThan)
	}
	if filters.Category != nil && *filters.Category != "" {
		parts = append(parts, "category:"+*filters.Category)
	}
	if filters.Sender != nil && *filters.Sender != "" {
		parts = append(parts, "from:"+*filters.Sender)
	}
	if filters.Label != nil && *filters.Label != "" {
		lbl := *filters.Label
		if strings.ContainsAny(lbl, " \t\"") {
			parts = append(parts, "label:"+quoteGmailValue(lbl))
		} else {
			parts = append(parts, "label:"+lbl)
		}
	}

	return strings.Join(parts, " ")
}

// GetUnsubscribeFromHeaders extracts an unsubscribe link and its type ("one-click" or "manual")
// from email headers using case-insensitive header name matching.
func GetUnsubscribeFromHeaders(headers []*gmailv1.MessagePartHeader) (link *string, unsubType *string) {
	hasOneClickPost := false
	for _, h := range headers {
		if h != nil && strings.EqualFold(h.Name, "List-Unsubscribe-Post") {
			hasOneClickPost = true
			break
		}
	}

	for _, h := range headers {
		if h == nil || !strings.EqualFold(h.Name, "List-Unsubscribe") {
			continue
		}

		val := h.Value
		if hasOneClickPost {
			if m := httpsLinkRe.FindStringSubmatch(val); len(m) > 1 {
				return models.StrPtr(m[1]), models.StrPtr("one-click")
			}
		}

		if m := httpsLinkRe.FindStringSubmatch(val); len(m) > 1 {
			return models.StrPtr(m[1]), models.StrPtr("manual")
		}

		if m := mailtoLinkRe.FindStringSubmatch(val); len(m) > 1 {
			return models.StrPtr(m[1]), models.StrPtr("manual")
		}
	}

	return nil, nil
}

// GetSenderInfo extracts the sender display name and email address from the From header.
func GetSenderInfo(headers []*gmailv1.MessagePartHeader) (name, email string) {
	for _, h := range headers {
		if h == nil || !strings.EqualFold(h.Name, "From") {
			continue
		}
		fromVal := h.Value
		if m := fromHeaderRe.FindStringSubmatch(fromVal); len(m) > 2 {
			n := strings.Trim(strings.TrimSpace(m[1]), `"`)
			e := strings.TrimSpace(m[2])
			if n == "" {
				n = e
			}
			return n, e
		}
		return fromVal, fromVal
	}
	return "Unknown", "unknown"
}

// GetSubject extracts the Subject header (case-insensitive) or returns "(No Subject)".
func GetSubject(headers []*gmailv1.MessagePartHeader) string {
	for _, h := range headers {
		if h != nil && strings.EqualFold(h.Name, "Subject") {
			return h.Value
		}
	}
	return "(No Subject)"
}

// ValidateSender checks whether sender is a valid email address or domain name.
func ValidateSender(sender string) bool {
	return emailSenderRe.MatchString(sender) || domainSenderRe.MatchString(sender)
}

// BuildSenderQuery trims and validates sender and returns a quoted Gmail from: query
// term to prevent Gmail search query injection.
func BuildSenderQuery(sender string) (string, error) {
	trimmed := strings.TrimSpace(sender)
	if !ValidateSender(trimmed) {
		return "", fmt.Errorf("invalid sender format: must be a valid email address or domain")
	}
	return fmt.Sprintf(`from:"%s"`, trimmed), nil
}

func quoteGmailValue(val string) string {
	escaped := strings.ReplaceAll(val, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func getHeaderValue(headers []*gmailv1.MessagePartHeader, name string) string {
	for _, h := range headers {
		if h != nil && strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}
