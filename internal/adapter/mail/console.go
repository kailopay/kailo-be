package mail

import (
	"context"
	"log/slog"
	"net/url"
	"strings"

	"github.com/febry3/kailopay-be/internal/usecase"
)

// ConsoleSender delivers authentication links by logging them. It is the
// sandbox implementation of the usecase EmailSender port; SMTP or a provider
// API can replace it without touching the usecase layer.
type ConsoleSender struct {
	logger *slog.Logger
}

func NewConsoleSender(logger *slog.Logger) *ConsoleSender {
	if logger == nil {
		logger = slog.Default()
	}
	return &ConsoleSender{logger: logger}
}

func (s *ConsoleSender) SendEmailVerification(_ context.Context, email, link string) error {
	s.logger.Info("email verification queued", slog.String("email", email), slog.String("link_redacted", redactAuthLink(link)))
	return nil
}

func (s *ConsoleSender) SendPasswordReset(_ context.Context, email, link string) error {
	s.logger.Info("password reset queued", slog.String("email", email), slog.String("link_redacted", redactAuthLink(link)))
	return nil
}

// redactAuthLink keeps scheme, host, and path for correlation and replaces
// every query value so single-use tokens are not written to logs.
func redactAuthLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "[redacted-invalid-link]"
	}
	query := parsed.Query()
	for key := range query {
		query.Set(key, "[REDACTED]")
	}
	parsed.RawQuery = query.Encode()
	parsed.Fragment = ""
	return parsed.String()
}

var _ usecase.EmailSender = (*ConsoleSender)(nil)
