package mail

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestConsoleSenderRedactsLinks(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	sender := NewConsoleSender(logger)

	link := "https://app.example.com/verify?token=do-not-log-me"
	if err := sender.SendEmailVerification(context.Background(), "user@example.com", link); err != nil {
		t.Fatalf("SendEmailVerification() error = %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "do-not-log-me") {
		t.Fatalf("log contains raw token: %s", out)
	}
	if !strings.Contains(out, "user@example.com") {
		t.Fatalf("log missing recipient correlation: %s", out)
	}
	if !strings.Contains(out, "link_redacted=") {
		t.Fatalf("log missing redacted link field: %s", out)
	}
}

func TestRedactAuthLink(t *testing.T) {
	t.Parallel()

	got := redactAuthLink("https://app.example.com/reset?token=abc123")
	if strings.Contains(got, "abc123") {
		t.Fatalf("redacted link contains secret: %q", got)
	}
	if !strings.HasPrefix(got, "https://app.example.com/reset") {
		t.Fatalf("redactAuthLink() = %q", got)
	}
	if redactAuthLink("not-a-url") != "[redacted-invalid-link]" {
		t.Fatalf("invalid link was not redacted")
	}
}
