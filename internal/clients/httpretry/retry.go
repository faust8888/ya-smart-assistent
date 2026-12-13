package httpretry

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	maxRetries       = 3
	initialBackoff   = 250 * time.Millisecond
	maxRetryAfter    = 10 * time.Second
	maxDiscardedBody = 32 << 10
)

// Do retries only transient HTTP status responses. Network errors are returned
// immediately because the remote service may already have processed the request.
func Do(ctx context.Context, client *http.Client, request *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		attemptRequest := request.Clone(ctx)
		if attempt > 0 {
			if request.GetBody == nil {
				return nil, http.ErrBodyNotAllowed
			}
			body, err := request.GetBody()
			if err != nil {
				return nil, err
			}
			attemptRequest.Body = body
		}

		response, err := client.Do(attemptRequest)
		if err != nil {
			return nil, err
		}
		if !retryableStatus(response.StatusCode) || attempt == maxRetries {
			return response, nil
		}

		delay := initialBackoff << attempt
		if retryAfter := parseRetryAfter(response.Header.Get("Retry-After")); retryAfter > delay {
			delay = retryAfter
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxDiscardedBody))
		_ = response.Body.Close()

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func retryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func parseRetryAfter(value string) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, maxRetryAfter)
	}
	if timestamp, err := http.ParseTime(value); err == nil {
		if delay := time.Until(timestamp); delay > 0 {
			return min(delay, maxRetryAfter)
		}
	}
	return 0
}
