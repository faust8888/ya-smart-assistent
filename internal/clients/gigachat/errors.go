package gigachat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"

	"smart-assistent/internal/textutil"
)

// HTTPError retains the provider's JSON diagnostic, without dumping a raw body.
type HTTPError struct {
	Status    int
	Message   string
	RequestID string
}

func (e *HTTPError) Error() string {
	result := fmt.Sprintf("GigaChat HTTP %d", e.Status)
	if e.Message != "" {
		result += ": " + e.Message
	}
	if e.RequestID != "" {
		result += " (request_id=" + e.RequestID + ")"
	}
	return result
}
func (c *Client) responseError(req *http.Request, resp *http.Response) error {
	var body struct {
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err == nil && len(data) <= 8192 && json.Unmarshal(data, &body) == nil && body.Message == "" {
		if json.Unmarshal(body.Error, &body.Message) != nil {
			var detail struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(body.Error, &detail) == nil {
				body.Message = detail.Message
			}
		}
	}
	clean := func(value string) string {
		// Use the request's bearer token, so no shared token-cache read is needed.
		auth := req.Header.Get("Authorization")
		_, secret, _ := strings.Cut(auth, " ")
		for _, s := range []string{c.credentials, secret} {
			if s != "" {
				value = strings.ReplaceAll(value, s, "[REDACTED]")
			}
		}
		value = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, value)
		return textutil.Truncate(value, 512)
	}
	return &HTTPError{Status: resp.StatusCode, Message: clean(body.Message), RequestID: clean(resp.Header.Get("X-Request-ID"))}
}
