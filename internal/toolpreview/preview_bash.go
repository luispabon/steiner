package toolpreview

import "encoding/json"

func buildBashPreview(arguments map[string]any, result string) Preview {
	var payload struct {
		ExitCode  int    `json:"exit_code"`
		Truncated bool   `json:"truncated,omitempty"`
		Output    string `json:"output"`
	}
	if err := json.Unmarshal([]byte(result), &payload); err != nil {
		return plainToolPreview()
	}

	return Preview{
		Kind:      KindBash,
		Command:   rawStringArg(arguments, "command"),
		ExitCode:  payload.ExitCode,
		Truncated: payload.Truncated,
		Output:    payload.Output,
	}
}
