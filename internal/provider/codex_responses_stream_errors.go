package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func responsesFailedError(response responsesResponse) error {
	msg, code := "", ""
	if response.Error != nil {
		msg = response.Error.Message
		code = strings.Trim(strings.TrimSpace(string(response.Error.Code)), `"`)
		if code == "null" {
			code = ""
		}
	}
	sentinel := errResponsesStreamFailed
	if transientResponsesFailureCodes[code] {
		sentinel = errResponsesStreamFailedTransient
	}
	switch {
	case msg != "" && code != "":
		return fmt.Errorf("%w: %s (code %s)", sentinel, msg, code)
	case msg != "":
		return fmt.Errorf("%w: %s", sentinel, msg)
	case code != "":
		return fmt.Errorf("%w: code %s", sentinel, code)
	}
	return sentinel
}

// transientResponsesFailureCodes are response.failed error codes that reflect
// server load rather than a verdict on the request, so a resend may succeed.
var transientResponsesFailureCodes = map[string]bool{
	"server_error":        true,
	"rate_limit_exceeded": true,
}

// frameStatus parses a frame's status field leniently: absent, null, a bare
// integer, or a quoted integer string. It returns (0, false) when raw does
// not decode to an integer.
func frameStatus(raw json.RawMessage) (int, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	s = strings.Trim(s, `"`)
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// responsesFrameHTTPError converts a status-bearing error frame (status >= 400)
// into an *HTTPError so it can be classified like an HTTP response. It returns
// nil for frames without a status or with a status below 400.
func responsesFrameHTTPError(payload *responsesStreamEvent, frame string) *HTTPError {
	status, ok := frameStatus(payload.Status)
	if !ok {
		status, ok = frameStatus(payload.StatusCode)
	}
	if !ok || status < 400 {
		return nil
	}
	header := http.Header{}
	for k, raw := range payload.Headers {
		header.Set(k, strings.Trim(string(raw), `"`))
	}
	return &HTTPError{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       frame,
		Header:     header,
	}
}
