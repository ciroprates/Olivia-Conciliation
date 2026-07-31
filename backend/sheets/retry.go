package sheets

import (
	"errors"
	"time"

	"google.golang.org/api/googleapi"
)

// Default retry policy for transient Google Sheets API failures.
const (
	defaultRetryAttempts = 4
	defaultRetryBackoff  = 250 * time.Millisecond
)

// isRetryable reports whether err is a transient Google API error worth retrying:
// a 5xx (server-side, e.g. "Error 500: Internal error encountered.") or a 429
// (rate limit). Client errors (4xx other than 429) are permanent and not retried.
func isRetryable(err error) bool {
	var gerr *googleapi.Error
	if errors.As(err, &gerr) {
		return gerr.Code == 429 || (gerr.Code >= 500 && gerr.Code <= 599)
	}
	return false
}

// retryTransient calls fn up to attempts times, retrying only while it returns a
// transient error (see isRetryable). Backoff grows exponentially from baseBackoff.
// It returns nil on success or the last error once attempts are exhausted / the
// error is permanent.
//
// Note: appends are not idempotent. A 5xx can be returned even after the row was
// written server-side, so a retry may duplicate a row. For the ES/REJ sheets this
// path feeds an audit trail where a rare duplicate is tolerable and preferable to
// failing the whole operation, and we follow Google's guidance to retry 5xx/429.
// Do not reuse this for writes where a duplicate would break correctness.
func retryTransient(attempts int, baseBackoff time.Duration, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		err = fn()
		if err == nil || !isRetryable(err) {
			return err
		}
		if i < attempts-1 {
			time.Sleep(baseBackoff * time.Duration(1<<i))
		}
	}
	return err
}
