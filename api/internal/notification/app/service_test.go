package app

import (
	"context"
	"errors"
	"testing"
)

func TestNextStatus(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		attempts   int
		max        int
		wantStatus string
	}{
		{"success", nil, 1, 3, StatusSent},
		{"retryable failure", errors.New("boom"), 1, 3, StatusPending},
		{"failure at max", errors.New("boom"), 3, 3, StatusFailed},
		{"failure past max", errors.New("boom"), 4, 3, StatusFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := nextStatus(c.err, c.attempts, c.max); got != c.wantStatus {
				t.Fatalf("nextStatus() = %q, want %q", got, c.wantStatus)
			}
		})
	}
}

func TestInitialStatus(t *testing.T) {
	if got := initialStatus(""); got != StatusSkipped {
		t.Fatalf("initialStatus(empty) = %q, want skipped", got)
	}
	if got := initialStatus("  "); got != StatusSkipped {
		t.Fatalf("initialStatus(blank) = %q, want skipped", got)
	}
	if got := initialStatus("a@b.c"); got != StatusPending {
		t.Fatalf("initialStatus(email) = %q, want pending", got)
	}
}

func TestDedupeKey(t *testing.T) {
	if got := dedupeKey("evt-1", "order_confirmation"); got != "evt-1:order_confirmation" {
		t.Fatalf("dedupeKey() = %q", got)
	}
}

func TestProcessOnceSkipsWhenSMTPDisabled(t *testing.T) {
	s := &Service{Sender: nil}
	res, err := s.ProcessOnce(context.Background())
	if err != nil {
		t.Fatalf("ProcessOnce with disabled SMTP returned error: %v", err)
	}
	if res.Sent != 0 || res.Skipped != 0 || res.Failed != 0 {
		t.Fatalf("ProcessOnce with disabled SMTP should be a no-op, got %+v", res)
	}
}

func TestDefaultServiceConfig(t *testing.T) {
	s := New(nil, nil)
	if s.MaxAttempts != 3 {
		t.Fatalf("MaxAttempts = %d, want 3", s.MaxAttempts)
	}
	if s.Batch != 50 {
		t.Fatalf("Batch = %d, want 50", s.Batch)
	}
	if s.From != "no-reply@niceshoply.local" {
		t.Fatalf("From = %q", s.From)
	}
	if s.maxAttempts() != 3 || s.batch() != 50 {
		t.Fatalf("unexpected derived config")
	}
}
