package acp

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
)

// convertMCPServers converts editor-supplied ACP MCP declarations into runtime
// config values. It validates structure only: no command is run, no URL is
// contacted, and errors never include env values or header values.
func convertMCPServers(servers []sdk.McpServer) (map[string]config.MCPServerConfig, error) {
	out := make(map[string]config.MCPServerConfig, len(servers))
	for i, server := range servers {
		variants := 0
		if server.Stdio != nil {
			variants++
		}
		if server.Http != nil {
			variants++
		}
		if server.Sse != nil {
			variants++
		}
		switch {
		case variants == 0:
			return nil, fmt.Errorf("mcp server %d: empty declaration", i)
		case variants > 1:
			return nil, fmt.Errorf("mcp server %d: ambiguous declaration with multiple transports", i)
		case server.Sse != nil:
			return nil, fmt.Errorf("mcp server %q: sse transport is not supported", server.Sse.Name)
		}

		var (
			name string
			srv  config.MCPServerConfig
			err  error
		)
		if server.Stdio != nil {
			name = server.Stdio.Name
			srv, err = convertStdioMCPServer(server.Stdio)
		} else {
			name = server.Http.Name
			srv, err = convertHTTPMCPServer(server.Http)
		}
		if err != nil {
			return nil, err
		}
		if _, exists := out[name]; exists {
			return nil, fmt.Errorf("mcp server %q: duplicate server name", name)
		}
		out[name] = srv
	}
	return out, nil
}

func convertStdioMCPServer(srv *sdk.McpServerStdio) (config.MCPServerConfig, error) {
	if err := validateMCPName(srv.Name); err != nil {
		return config.MCPServerConfig{}, err
	}
	if srv.Command == "" {
		return config.MCPServerConfig{}, fmt.Errorf("mcp server %q: command is required", srv.Name)
	}
	env, err := convertEnvVariables(srv.Name, srv.Env)
	if err != nil {
		return config.MCPServerConfig{}, err
	}
	return config.MCPServerConfig{
		Enabled:   true,
		Transport: "stdio",
		Command:   srv.Command,
		Args:      slices.Clone(srv.Args),
		Env:       env,
	}, nil
}

func convertHTTPMCPServer(srv *sdk.McpServerHttpInline) (config.MCPServerConfig, error) {
	if err := validateMCPName(srv.Name); err != nil {
		return config.MCPServerConfig{}, err
	}
	if err := validateMCPURL(srv.Name, srv.Url); err != nil {
		return config.MCPServerConfig{}, err
	}
	headers, err := convertHTTPHeaders(srv.Name, srv.Headers)
	if err != nil {
		return config.MCPServerConfig{}, err
	}
	return config.MCPServerConfig{
		Enabled:   true,
		Transport: "http",
		URL:       srv.Url,
		Headers:   headers,
	}, nil
}

func validateMCPName(name string) error {
	if name == "" {
		return errors.New("mcp server: name is required")
	}
	if strings.Contains(name, "__") {
		return fmt.Errorf("mcp server %q: name must not contain \"__\" (the naming delimiter)", name)
	}
	return nil
}

func validateMCPURL(name, rawURL string) error {
	if rawURL == "" {
		return fmt.Errorf("mcp server %q: url is required", name)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		// Never echo rawURL: it may carry credentials or tokens.
		return fmt.Errorf("mcp server %q: url must be an http or https URL with a host", name)
	}
	return nil
}

func convertEnvVariables(serverName string, entries []sdk.EnvVariable) (map[string]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	env := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.Name == "" || strings.ContainsAny(entry.Name, "=\x00") {
			return nil, fmt.Errorf("mcp server %q: invalid environment variable name", serverName)
		}
		if _, exists := env[entry.Name]; exists {
			return nil, fmt.Errorf("mcp server %q: duplicate environment variable %q", serverName, entry.Name)
		}
		env[entry.Name] = entry.Value
	}
	return env, nil
}

func convertHTTPHeaders(serverName string, entries []sdk.HttpHeader) (map[string]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	headers := make(map[string]string, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if !validHTTPHeaderName(entry.Name) {
			return nil, fmt.Errorf("mcp server %q: invalid header name", serverName)
		}
		if strings.ContainsAny(entry.Value, "\r\n\x00") {
			// Never echo entry.Value: it may carry credentials.
			return nil, fmt.Errorf("mcp server %q: header %q has an invalid value", serverName, entry.Name)
		}
		canonical := strings.ToLower(entry.Name)
		if _, exists := seen[canonical]; exists {
			return nil, fmt.Errorf("mcp server %q: duplicate header %q", serverName, entry.Name)
		}
		seen[canonical] = struct{}{}
		headers[entry.Name] = entry.Value
	}
	return headers, nil
}

// validHTTPHeaderName reports whether name is a non-empty RFC 7230 token.
func validHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		switch {
		case b >= '0' && b <= '9', b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z':
		case strings.IndexByte("!#$%&'*+-.^_`|~", b) >= 0:
		default:
			return false
		}
	}
	return true
}
