package agent

import (
	"github.com/luispabon/steiner/internal/evt"
)

func summarizeTextPreview(text string, limit int) string {
	return evt.TruncateWithEllipsis(text, limit)
}
