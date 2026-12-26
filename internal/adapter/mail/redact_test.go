package mail

import (
	"strings"
	"testing"
)

func TestRedactAuthLink(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		secret  string
		wantSub string
		invalid bool
	}{
		{
			name:    "verification token redacted",
			in:      "https://app.example.com/verify?token=super-secret&foo=bar",
			secret:  "super-secret",
			wantSub: "https://app.example.com/verify",
		},
		{
			name:    "password reset",
			in:      "https://app.example.com/reset?token=abc123",
			secret:  "abc123",
			wantSub: "https://app.example.com/reset",
		},
		{
			name:    "invalid",
			in:      "not-a-url",
			invalid: true,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactAuthLink(tt.in)
			if tt.invalid {
				if got != "[redacted-invalid-link]" {
					t.Fatalf("redactAuthLink() = %q, want invalid marker", got)
				}
				return
			}
			if !strings.HasPrefix(got, tt.wantSub) {
				t.Fatalf("redactAuthLink() = %q, want prefix %q", got, tt.wantSub)
			}
			if strings.Contains(got, tt.secret) {
				t.Fatalf("redacted link contains secret: %q", got)
			}
			if !strings.Contains(got, "REDACTED") {
				t.Fatalf("redacted link missing placeholder: %q", got)
			}
		})
	}
}
