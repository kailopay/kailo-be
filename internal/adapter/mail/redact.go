package mail

import (
	"net/url"
	"strings"
)

// redactAuthLink returns a link safe for logs: scheme, host, and path are kept;
// every query parameter value is replaced so single-use tokens are not emitted.
func redactAuthLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[redacted-invalid-link]"
	}
	q := u.Query()
	for key := range q {
		q.Set(key, "[REDACTED]")
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String()
}
