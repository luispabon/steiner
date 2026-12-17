package provider

import (
	"errors"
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
