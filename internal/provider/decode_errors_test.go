package provider

import (
	"errors"
	"strings"
	"testing"
)

func TestWrapUnexpectedJSONEnd(t *testing.T) {
	truncated := errors.New("unexpected end of JSON input")
	malformed := errors.New("invalid character 'x' looking for beginning of value")
	tests := []struct {
		name      string
		err       error
		wantIs    error
		wantOther error
		wantText  string
	}{
		{
			name:      "truncated payload keeps the unexpected sentinel",
			err:       truncated,
			wantIs:    errDecodeStreamChunkUnexpected,
			wantOther: errDecodeStreamChunk,
			wantText:  "decode stream chunk unexpected end of JSON input: unexpected end of JSON input",
		},
		{
			name:      "malformed payload keeps the chunk sentinel",
			err:       malformed,
			wantIs:    errDecodeStreamChunk,
			wantOther: errDecodeStreamChunkUnexpected,
			wantText:  "decode stream chunk: invalid character 'x' looking for beginning of value",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := wrapUnexpectedJSONEnd(tt.err)
			if !errors.Is(got, tt.wantIs) {
				t.Errorf("errors.Is(%v, %v) = false, want true", got, tt.wantIs)
			}
			if errors.Is(got, tt.wantOther) {
				t.Errorf("errors.Is(%v, %v) = true, want false", got, tt.wantOther)
			}
			if !errors.Is(got, tt.err) {
				t.Errorf("wrapped error %v does not unwrap to the original decode error", got)
			}
			if got.Error() != tt.wantText {
				t.Errorf("Error() = %q, want %q", got.Error(), tt.wantText)
			}
		})
	}
}

// TestStreamDecodersWrapMalformedJSON feeds truncated and malformed JSON through
// each stream-event decoder so the wrapped sentinel reaches the callers that
// classify retryable decode failures.
func TestStreamDecodersWrapMalformedJSON(t *testing.T) {
	decoders := []struct {
		name   string
		decode func(string) error
	}{
		{
			name: "decodeAnthropicStreamEvent",
			decode: func(data string) error {
				_, err := decodeAnthropicStreamEvent(data)
				return err
			},
		},
		{
			name: "processStreamEvent",
			decode: func(event string) error {
				_, err := processStreamEvent(&openAIStreamState{}, event, func(ChatChunk) error { return nil })
				return err
			},
		},
		{
			name: "decodeResponsesStreamEventText",
			decode: func(event string) error {
				_, err := decodeResponsesStreamEventText(event)
				return err
			},
		},
	}
	payloads := []struct {
		name      string
		payload   string
		wantIs    error
		wantOther error
		wantCause string
	}{
		{
			name:      "truncated payload",
			payload:   `{"type":"content_block_delta"`,
			wantIs:    errDecodeStreamChunkUnexpected,
			wantOther: errDecodeStreamChunk,
			wantCause: "unexpected end of JSON input",
		},
		{
			name:      "malformed payload",
			payload:   `{"type":}`,
			wantIs:    errDecodeStreamChunk,
			wantOther: errDecodeStreamChunkUnexpected,
			wantCause: "invalid character '}' looking for beginning of value",
		},
	}
	for _, decoder := range decoders {
		for _, payload := range payloads {
			t.Run(decoder.name+"/"+payload.name, func(t *testing.T) {
				err := decoder.decode(payload.payload)
				if !errors.Is(err, payload.wantIs) {
					t.Errorf("errors.Is(%v, %v) = false, want true", err, payload.wantIs)
				}
				if errors.Is(err, payload.wantOther) {
					t.Errorf("errors.Is(%v, %v) = true, want false", err, payload.wantOther)
				}
				if err == nil || !strings.Contains(err.Error(), payload.wantCause) {
					t.Errorf("error = %v, want it to keep cause %q", err, payload.wantCause)
				}
			})
		}
	}
}
