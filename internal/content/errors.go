package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"

	"my-bookmark/internal/infographic"
)

// ErrLLMUnavailable indicates that the configured Gemini model and region are
// unavailable for a non-rate-limit (non-429) reason.
var ErrLLMUnavailable = errors.New("LLM unavailable")

type APIError struct{ Status int }

func (e *APIError) Error() string { return fmt.Sprintf("Gemini returned HTTP %d", e.Status) }

func (e *APIError) Unwrap() error {
	if e.Status != 429 {
		return ErrLLMUnavailable
	}
	return nil
}

// summarizeAPIError extracts a short, safe summary from a JSON API error body.
func summarizeAPIError(body []byte) string {
	var payload struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	msg := strings.Join(strings.Fields(payload.Error.Message), " ")
	status := strings.TrimSpace(payload.Error.Status)
	if status == "" && msg == "" {
		return ""
	}
	if status != "" && msg != "" {
		return infographic.TruncateUTF8(status+": "+msg, 300)
	}
	if status != "" {
		return infographic.TruncateUTF8(status, 300)
	}
	return infographic.TruncateUTF8(msg, 300)
}

func Retryable(err error) bool {
	var api *APIError
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &network) ||
		(errors.As(err, &api) && (api.Status == 429 || api.Status >= 500))
}
