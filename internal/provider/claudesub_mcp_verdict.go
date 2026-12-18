package provider

// claudeSubCLIVerdict is how the CLI's own tool_result for a tool-use id
// compares with the call state steiner's MCP host holds. Only lost and mismatch
// mean the model was left without a result steiner produced.
type claudeSubCLIVerdict int

const (
	// claudeSubCLIIgnore means the envelope says nothing about delivery: an
	// unknown id, a call no tools/call ever opened, or one retired by cancel.
	claudeSubCLIIgnore claudeSubCLIVerdict = iota
	// claudeSubCLIOK means steiner claimed the call and both error flags agree.
	claudeSubCLIOK
	// claudeSubCLILost means steiner still holds the live, opened, unclaimed
	// call while the CLI recorded an error instead: the incident ordering.
	claudeSubCLILost
	// claudeSubCLIMismatch means steiner claimed a non-error result the CLI then
	// replaced with an error, so the handler wrote to a dead stream.
	claudeSubCLIMismatch
)

// claudeSubCLIVerdictReason names a verdict the delivery audit keeps: lost or
// mismatch, or empty for a verdict that says nothing about delivery.
func claudeSubCLIVerdictReason(verdict claudeSubCLIVerdict) string {
	switch verdict {
	case claudeSubCLILost:
		return claudeSubAuditLost
	case claudeSubCLIMismatch:
		return claudeSubAuditMismatch
	default:
		return ""
	}
}

// noteCLIResult compares one CLI tool_result envelope with the host's call state
// under h.mu and does no I/O. A live call the CLI's tools/call opened is lost,
// because its handler never claimed a result; a live call no tools/call ever
// opened was rejected by the CLI locally.
func (h *claudeSubMCPHost) noteCLIResult(id string, cliIsError bool) claudeSubCLIVerdict {
	if h == nil || id == "" {
		return claudeSubCLIIgnore
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if call, ok := h.calls[id]; ok {
		if !call.opened {
			return claudeSubCLIIgnore
		}
		return claudeSubCLILost
	}
	rec, ok := h.retired[id]
	if !ok || !rec.claimed {
		return claudeSubCLIIgnore
	}
	if cliIsError && !rec.isError {
		return claudeSubCLIMismatch
	}
	return claudeSubCLIOK
}
