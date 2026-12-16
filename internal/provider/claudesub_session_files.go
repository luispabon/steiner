package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// claudeSubWritePrivateFile writes content to dir/name as an exact-0o600 regular
// file. dir is the session's private 0o700 directory, created by start.
func claudeSubWritePrivateFile(dir, name, content string) (string, error) {
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create claude_subscription %s: %w", name, err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("set claude_subscription %s mode: %w", name, err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write claude_subscription %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close claude_subscription %s: %w", name, err)
	}
	return path, nil
}

// claudeSubSessionEnv builds the child environment for a session. When
// ToolOutputMaxBytes is zero steiner must not set MAX_MCP_OUTPUT_TOKENS at all,
// so the CLI keeps its own default; otherwise the shared helper maps the byte
// budget to the CLI's token budget.
func claudeSubSessionEnv(base []string, toolOutputMaxBytes int) []string {
	env := claudeSubChildEnv(base, toolOutputMaxBytes)
	if toolOutputMaxBytes <= 0 {
		env = claudeSubEnvWithout(env, claudeSubMaxMCPOutputTokensEnv)
	}
	return env
}

// claudeSubEnvWithout returns env without any key=... entries for key.
func claudeSubEnvWithout(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
