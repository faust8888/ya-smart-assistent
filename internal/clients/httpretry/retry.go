package httpretry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

type Config struct {
	MaxRetries       int           `koanf:"max_retries"`
	InitialBackoff   time.Duration `koanf:"initial_backoff"`
	MaxRetryAfter    time.Duration `koanf:"max_retry_after"`
	MaxDiscardedBody int64         `koanf:"max_discarded_body"`
}

func DefaultConfig() Config {
	return Config{MaxRetries: 3, InitialBackoff: 250 * time.Millisecond, MaxRetryAfter: 10 * time.Second, MaxDiscardedBody: 32 << 10}
}
func (c Config) Validate() error {
	if c.MaxRetries < 0 || c.MaxRetries > 30 || c.InitialBackoff <= 0 || c.MaxRetryAfter <= 0 || c.MaxDiscardedBody < 0 {
		return fmt.Errorf("invalid retry configuration: retries must be 0..30, delays positive and discarded body nonnegative")
	}
	if c.InitialBackoff > time.Duration(1<<63-1)>>c.MaxRetries {
		return fmt.Errorf("retry backoff overflows duration")
	}
	return nil
}

// Do retries only transient HTTP status responses. Network errors are returned
// immediately because the remote service may already have processed the request.
func Do(ctx context.Context, client *http.Client, request *http.Request, options ...Config) (*http.Response, error) {
	config := DefaultConfig()
	if len(options) > 0 {
		config = options[0]
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		attemptRequest := request.Clone(ctx)
		if attempt > 0 && request.Body != nil && request.Body != http.NoBody {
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
		if !retryableStatus(response.StatusCode) || attempt == config.MaxRetries {
			return response, nil
		}

		delay := config.InitialBackoff << attempt
		if retryAfter := parseRetryAfter(response.Header.Get("Retry-After"), config.MaxRetryAfter); retryAfter > delay {
			delay = retryAfter
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, config.MaxDiscardedBody))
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

func parseRetryAfter(value string, maximum time.Duration) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		if int64(seconds) > int64(maximum/time.Second) {
			return maximum
		}
		return min(time.Duration(seconds)*time.Second, maximum)
	}
	if timestamp, err := http.ParseTime(value); err == nil {
		if delay := time.Until(timestamp); delay > 0 {
			return min(delay, maximum)
		}
	}
	return 0
}
