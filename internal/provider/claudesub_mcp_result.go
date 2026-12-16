package provider

import (
	"encoding/base64"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// claudeSubMCPResult converts a stored result into MCP content: one text block
// (empty when Text is empty) plus one image block per decodable base64 image.
func claudeSubMCPResult(r claudeSubToolResult) *mcp.CallToolResult {
	content := make([]mcp.Content, 0, 1+len(r.Images))
	content = append(content, &mcp.TextContent{Text: r.Text})
	for _, img := range r.Images {
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			// Image blocks carry base64; skip anything that is not valid base64.
			continue
		}
		content = append(content, &mcp.ImageContent{MIMEType: img.MediaType, Data: raw})
	}
	return &mcp.CallToolResult{IsError: r.IsError, Content: content}
}

func claudeSubMCPTextResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: isError, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// claudeSubMCPCancelledResult is the error result returned for a tool call that
// was cancelled before it produced a result.
func claudeSubMCPCancelledResult() *mcp.CallToolResult {
	return claudeSubMCPTextResult("tool call cancelled", true)
}
