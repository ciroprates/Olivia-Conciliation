package sheets

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/api/googleapi"
)

func TestIsRetryable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("boom"), false},
		{"500 internal", &googleapi.Error{Code: 500}, true},
		{"503 unavailable", &googleapi.Error{Code: 503}, true},
		{"429 rate limit", &googleapi.Error{Code: 429}, true},
		{"400 bad request", &googleapi.Error{Code: 400}, false},
		{"404 not found", &googleapi.Error{Code: 404}, false},
		{"wrapped 500", &wrappedErr{&googleapi.Error{Code: 500}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetryable(tc.err); got != tc.want {
				t.Errorf("isRetryable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type wrappedErr struct{ inner error }

func (w *wrappedErr) Error() string { return "wrapped: " + w.inner.Error() }
func (w *wrappedErr) Unwrap() error { return w.inner }

func TestRetryTransient_SucceedsFirstTry(t *testing.T) {
	calls := 0
	err := retryTransient(3, time.Millisecond, func() error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestRetryTransient_RetriesThenSucceeds(t *testing.T) {
	calls := 0
	err := retryTransient(3, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return &googleapi.Error{Code: 500}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3", calls)
	}
}

func TestRetryTransient_ExhaustsAndReturnsLastError(t *testing.T) {
	calls := 0
	sentinel := &googleapi.Error{Code: 503}
	err := retryTransient(3, time.Millisecond, func() error {
		calls++
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3 (all attempts used)", calls)
	}
}

func TestRetryTransient_DoesNotRetryNonTransient(t *testing.T) {
	calls := 0
	sentinel := &googleapi.Error{Code: 400}
	err := retryTransient(3, time.Millisecond, func() error {
		calls++
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (no retry on 4xx)", calls)
	}
}
