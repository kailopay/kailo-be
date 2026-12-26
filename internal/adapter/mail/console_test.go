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
	if !strings.Contains(out, "link_redacted=") {
		t.Fatalf("log missing redacted link field: %s", out)
	}
}
