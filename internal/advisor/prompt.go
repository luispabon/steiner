package advisor

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/luispabon/steiner/internal/provider"
)

const (
	// Keep the task guidance in the system message. The conversation ends with
	// the agent's advisor tool call, whose question and any attached files are the task. If the final user message contains a question, it is authoritative; otherwise answer the question argument of the latest advisor call in the conversation.
	advisorSystemPrompt = "You are Steiner's internal advisor. The final user message defines the task: follow its question when present, or give general guidance when it says no question. Otherwise use the latest advisor call's question argument. Attached files are task context. Return a short advisory note for the main agent. Focus on risks, missing reasoning, and the most useful next move. Do not call tools, invent tool results, or address the end user directly."
	// advisorClosingPrompt stays short because Codex reuses only a cached prefix
	// near the end of an earlier request.
	advisorClosingPrompt        = "Answer the advisor question above."
	advisorGeneralClosingPrompt = "No question: give general guidance on the conversation above."

	// maxToolArgStringLen bounds any single string value inside a flattened
	// tool call's arguments. Longer strings (e.g. mutate's whole-file
	// content) are truncated with a size-preserving elision marker so the
	// advisor payload stays bounded without depending on conversation
	// position or budget, which would break prompt caching.
	maxToolArgStringLen = 1000

	// Caller-supplied files remain in the final message. The advisor question
	// is also capped in the tool-call line at maxAdvisorQuestionBytes.
	maxAdvisorFiles           = 8         // max number of files a single call may pass
	maxAdvisorFileBytes       = 32 * 1024 // per-file cap before truncation
	maxAdvisorFilesTotalBytes = 96 * 1024 // aggregate cap across all files before truncation
	maxAdvisorQuestionBytes   = 4000      // question cap before truncation
)

// elide truncates s to a max-byte prefix plus a size-preserving elision
// marker when s exceeds max bytes; otherwise it returns s unchanged.
func elide(s string, max int) string {
	return elideKnownTotal(s, max, len(s))
}

// elideKnownTotal is like elide but takes the true total byte length
// separately from s. Used when s was already capped before this call (e.g.
// a file read through a limited reader), so len(s) alone would misreport
// the real size in the elision marker.
func elideKnownTotal(s string, max, total int) string {
	if total <= max {
		return s
	}
	if len(s) > max {
		s = s[:max]
	}
	return fmt.Sprintf("%s…[elided, %d bytes total]", s, total)
}

// capToolArgStrings returns a deep copy of v with any string longer than
// maxToolArgStringLen replaced by a truncated prefix plus an elision marker
// that records the original byte length. Maps and slices are recursed into;
// all other values are returned unchanged.
func capToolArgStrings(v any) any {
	switch val := v.(type) {
	case string:
		return elide(val, maxToolArgStringLen)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			out[k] = capToolArgStrings(elem)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = capToolArgStrings(elem)
		}
		return out
	default:
		return val
	}
}

// flattenToolMessages converts tool_use/tool_result messages to plain text so
// the advisor request requires no toolConfig on the provider side.
func flattenToolMessages(messages []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, len(messages))
	for _, m := range messages {
		switch m.Role {
		case provider.MessageRoleTool:
			content := m.Content
			if content == "" {
				content = "(empty)"
			}
			var msgContent string
			if m.Name == ToolName {
				msgContent = fmt.Sprintf("Your earlier note (update if circumstances have changed):\n%s", content)
			} else {
				msgContent = fmt.Sprintf("[tool_result: %s]\n%s", m.Name, content)
			}
			out = append(out, provider.Message{
				Role:    provider.MessageRoleUser,
				Content: msgContent,
			})
		case provider.MessageRoleAssistant:
			if len(m.ToolCalls) == 0 {
				m.ReasoningContent = ""
				m.ProviderMetadata = nil
				out = append(out, m)
				continue
			}
			var sb strings.Builder
			if m.Content != "" {
				sb.WriteString(m.Content)
				sb.WriteByte('\n')
			}
			for _, tc := range m.ToolCalls {
				arguments := capToolArgStrings(tc.Arguments)
				if tc.Name == ToolName {
					arguments = capAdvisorQuestion(tc.Arguments)
				}
				argsJSON, err := json.Marshal(arguments)
				if err != nil {
					argsJSON = []byte(fmt.Sprintf("%v", tc.Arguments))
				}
				fmt.Fprintf(&sb, "[tool_call: %s %s]", tc.Name, argsJSON)
				sb.WriteByte('\n')
			}
			out = append(out, provider.Message{
				Role:    provider.MessageRoleAssistant,
				Content: strings.TrimSuffix(sb.String(), "\n"),
			})
		default:
			m.ReasoningContent = ""
			m.ProviderMetadata = nil
			out = append(out, m)
		}
	}
	return out
}

func capAdvisorQuestion(arguments map[string]any) map[string]any {
	out := make(map[string]any, len(arguments))
	for key, value := range arguments {
		if key == "question" {
			if question, ok := value.(string); ok {
				out[key] = elide(strings.TrimSpace(question), maxAdvisorQuestionBytes)
				continue
			}
		}
		out[key] = capToolArgStrings(value)
	}
	return out
}

// renderAdvisorFiles renders the caller-supplied files as labelled fenced
// code blocks, capping each file and the aggregate payload independently so
// the advisor suffix stays bounded regardless of how large the underlying
// files are.
func renderAdvisorFiles(files []advisorFile) string {
	if len(files) == 0 {
		return ""
	}
	var sb strings.Builder
	writeAdvisorFiles(&sb, files)
	return sb.String()
}

// advisorFilesRenderedLen returns the exact byte length renderAdvisorFiles
// would produce without allocating the rendered payload.
func advisorFilesRenderedLen(files []advisorFile) int {
	if len(files) == 0 {
		return 0
	}
	var counter countingWriter
	writeAdvisorFiles(&counter, files)
	return counter.n
}

// countingWriter discards written bytes and counts them.
type countingWriter struct{ n int }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	return len(p), nil
}

// writeAdvisorFiles writes the rendered files through w so rendering and
// length probing share the exact formatting, caps, and elision logic. Both
// sinks are in-memory and cannot fail, so write errors are intentionally
// ignored.
func writeAdvisorFiles(w io.Writer, files []advisorFile) {
	remaining := maxAdvisorFilesTotalBytes
	for _, f := range files {
		if f.Deduped {
			_, _ = fmt.Fprintf(w, "File: %s (already fully present above from an earlier read in this conversation; content unchanged)\n\n", f.DisplayPath)
			continue
		}
		content := elideKnownTotal(f.Content, maxAdvisorFileBytes, f.TotalBytes)
		if len(content) > remaining {
			content = elide(content, remaining)
		}
		remaining -= len(content)
		if remaining < 0 {
			remaining = 0
		}
		_, _ = fmt.Fprintf(w, "File: %s\n```\n%s\n```\n\n", f.DisplayPath, content)
	}
}

// buildMessages assembles an append-only advisor request. The conversation
// snapshot is flattened in full before the final user message, which contains
// files, any fallback question, and a short closing line.
func buildMessages(snapshot []provider.Message, question string, files []advisorFile) []provider.Message {
	transcript := flattenToolMessages(snapshot)
	messages := make([]provider.Message, 0, len(transcript)+2)
	messages = append(messages, provider.Message{Role: provider.MessageRoleSystem, Content: advisorSystemPrompt})
	messages = append(messages, provider.CloneMessages(transcript)...)

	var suffix strings.Builder
	suffix.WriteString(renderAdvisorFiles(files))
	trimmedQuestion := strings.TrimSpace(question)
	if trimmedQuestion == "" {
		if suffix.Len() > 0 {
			suffix.WriteByte('\n')
		}
		suffix.WriteString(advisorGeneralClosingPrompt)
	} else {
		if !trailingAdvisorQuestionMatches(snapshot, question) {
			suffix.WriteString(elide(trimmedQuestion, maxAdvisorQuestionBytes))
			suffix.WriteString("\n\n")
		}
		suffix.WriteString(advisorClosingPrompt)
	}
	messages = append(messages, provider.Message{Role: provider.MessageRoleUser, Content: suffix.String()})
	return messages
}

func trailingAdvisorQuestionMatches(snapshot []provider.Message, question string) bool {
	for i := len(snapshot) - 1; i >= 0; i-- {
		message := snapshot[i]
		if message.Role != provider.MessageRoleAssistant || len(message.ToolCalls) == 0 {
			continue
		}
		for _, trailing := range snapshot[i+1:] {
			if trailing.Role != provider.MessageRoleTool {
				return false
			}
		}
		if len(snapshot)-i-1 >= len(message.ToolCalls) {
			return false
		}
		count := 0
		matched := false
		for _, call := range message.ToolCalls {
			if call.Name != ToolName {
				continue
			}
			count++
			q, ok := call.Arguments["question"].(string)
			matched = ok && q == question
		}
		return count == 1 && matched
	}
	return false
}
