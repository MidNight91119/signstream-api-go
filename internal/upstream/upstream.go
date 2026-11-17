// Package upstream describes failures of the services this API calls (Cerebras, Exa, YouTube).
package upstream

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// StatusError is a non-2xx answer from an upstream service.
// It never carries the response body, which could echo request data.
type StatusError struct {
	Service string
	Status  int
	// RetryAfter is the Retry-After header in seconds, or "" when absent.
	RetryAfter string
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s answered HTTP %d", e.Service, e.Status) }

// FromResponse builds a StatusError for a failed response.
func FromResponse(service string, res *http.Response) *StatusError {
	return &StatusError{Service: service, Status: res.StatusCode, RetryAfter: res.Header.Get("Retry-After")}
}

// RateLimit reports whether err is an HTTP 429 and, when the service said so, how long to wait.
func RateLimit(err error) (limited bool, retryAfter time.Duration, hasRetryAfter bool) {
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusTooManyRequests {
		return false, 0, false
	}
	seconds, perr := strconv.ParseFloat(strings.TrimSpace(se.RetryAfter), 64)
	if perr != nil || seconds < 0 {
		return true, 0, false
	}
	return true, time.Duration(seconds * float64(time.Second)), true
}
