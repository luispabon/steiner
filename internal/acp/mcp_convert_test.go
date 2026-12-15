package acp

import (
	"reflect"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
)

func TestConvertMCPServersSupported(t *testing.T) {
	tests := []struct {
		name    string
		servers []sdk.McpServer
		want    map[string]config.MCPServerConfig
	}{
		{
			name:    "empty",
			servers: nil,
			want:    map[string]config.MCPServerConfig{},
		},
		{
			name: "stdio",
			servers: []sdk.McpServer{{Stdio: &sdk.McpServerStdio{
				Name:    "local",
				Command: "/nonexistent/mcp-server",
				Args:    []string{"--flag", "value"},
				Env: []sdk.EnvVariable{
					{Name: "TOKEN", Value: "env-secret"},
					{Name: "MODE", Value: "strict"},
				},
			}}},
			want: map[string]config.MCPServerConfig{
				"local": {
					Enabled:   true,
					Transport: "stdio",
					Command:   "/nonexistent/mcp-server",
					Args:      []string{"--flag", "value"},
					Env:       map[string]string{"TOKEN": "env-secret", "MODE": "strict"},
				},
			},
		},
		{
			name: "http",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name: "remote",
				Url:  "https://mcp.example.test/v1",
				Headers: []sdk.HttpHeader{
					{Name: "Authorization", Value: "Bearer header-secret"},
					{Name: "X-Tenant", Value: "acme"},
				},
			}}},
			want: map[string]config.MCPServerConfig{
				"remote": {
					Enabled:   true,
					Transport: "http",
					URL:       "https://mcp.example.test/v1",
					Headers:   map[string]string{"Authorization": "Bearer header-secret", "X-Tenant": "acme"},
				},
			},
		},
		{
			name: "stdio and http together",
			servers: []sdk.McpServer{
				{Stdio: &sdk.McpServerStdio{Name: "local", Command: "mcp"}},
				{Http: &sdk.McpServerHttpInline{Name: "remote", Url: "http://localhost:8080/mcp"}},
			},
			want: map[string]config.MCPServerConfig{
				"local":  {Enabled: true, Transport: "stdio", Command: "mcp"},
				"remote": {Enabled: true, Transport: "http", URL: "http://localhost:8080/mcp"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := convertMCPServers(tc.servers)
			if err != nil {
				t.Fatalf("convertMCPServers() error = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("convertMCPServers() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestConvertMCPServersRejects(t *testing.T) {
	const (
		envSecret    = "ENV_SECRET_VALUE_123"
		headerSecret = "HEADER_SECRET_VALUE_456"
		urlSecret    = "url-secret-789"
	)
	tests := []struct {
		name       string
		servers    []sdk.McpServer
		wantSubstr string
		secrets    []string
	}{
		{
			name:       "sse",
			servers:    []sdk.McpServer{{Sse: &sdk.McpServerSseInline{Name: "legacy", Url: "https://example.test/sse"}}},
			wantSubstr: "sse",
		},
		{
			name:       "empty declaration",
			servers:    []sdk.McpServer{{}},
			wantSubstr: "empty declaration",
		},
		{
			name: "multiple transports",
			servers: []sdk.McpServer{{
				Stdio: &sdk.McpServerStdio{Name: "both", Command: "mcp"},
				Http:  &sdk.McpServerHttpInline{Name: "both", Url: "https://example.test/mcp"},
			}},
			wantSubstr: "ambiguous",
		},
		{
			name:       "stdio empty name",
			servers:    []sdk.McpServer{{Stdio: &sdk.McpServerStdio{Command: "mcp"}}},
			wantSubstr: "name is required",
		},
		{
			name:       "name delimiter",
			servers:    []sdk.McpServer{{Stdio: &sdk.McpServerStdio{Name: "bad__name", Command: "mcp"}}},
			wantSubstr: "naming delimiter",
		},
		{
			name: "duplicate server names",
			servers: []sdk.McpServer{
				{Stdio: &sdk.McpServerStdio{Name: "dup", Command: "one"}},
				{Http: &sdk.McpServerHttpInline{Name: "dup", Url: "https://example.test/mcp"}},
			},
			wantSubstr: "duplicate server name",
		},
		{
			name:       "stdio missing command",
			servers:    []sdk.McpServer{{Stdio: &sdk.McpServerStdio{Name: "local"}}},
			wantSubstr: "command is required",
		},
		{
			name: "stdio duplicate env",
			servers: []sdk.McpServer{{Stdio: &sdk.McpServerStdio{
				Name:    "local",
				Command: "mcp",
				Env: []sdk.EnvVariable{
					{Name: "TOKEN", Value: envSecret},
					{Name: "TOKEN", Value: "other-secret"},
				},
			}}},
			wantSubstr: "duplicate environment variable",
			secrets:    []string{envSecret, "other-secret"},
		},
		{
			name: "stdio empty env name",
			servers: []sdk.McpServer{{Stdio: &sdk.McpServerStdio{
				Name:    "local",
				Command: "mcp",
				Env:     []sdk.EnvVariable{{Name: "", Value: envSecret}},
			}}},
			wantSubstr: "invalid environment variable name",
			secrets:    []string{envSecret},
		},
		{
			name:       "http missing url",
			servers:    []sdk.McpServer{{Http: &sdk.McpServerHttpInline{Name: "remote"}}},
			wantSubstr: "url is required",
		},
		{
			name: "http invalid scheme",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name: "remote",
				Url:  "ftp://user:" + urlSecret + "@example.test/mcp",
			}}},
			wantSubstr: "http or https",
			secrets:    []string{urlSecret},
		},
		{
			name: "http url without host",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name: "remote",
				Url:  "https:///" + urlSecret,
			}}},
			wantSubstr: "http or https",
			secrets:    []string{urlSecret},
		},
		{
			name: "http duplicate headers case insensitive",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name: "remote",
				Url:  "https://example.test/mcp",
				Headers: []sdk.HttpHeader{
					{Name: "Authorization", Value: headerSecret},
					{Name: "authorization", Value: "other-header-secret"},
				},
			}}},
			wantSubstr: "duplicate header",
			secrets:    []string{headerSecret, "other-header-secret"},
		},
		{
			name: "http empty header name",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name:    "remote",
				Url:     "https://example.test/mcp",
				Headers: []sdk.HttpHeader{{Name: "", Value: headerSecret}},
			}}},
			wantSubstr: "invalid header name",
			secrets:    []string{headerSecret},
		},
		{
			name: "http invalid header name",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name:    "remote",
				Url:     "https://example.test/mcp",
				Headers: []sdk.HttpHeader{{Name: "Bad Header", Value: headerSecret}},
			}}},
			wantSubstr: "invalid header name",
			secrets:    []string{headerSecret},
		},
		{
			name: "http header value newline",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name:    "remote",
				Url:     "https://example.test/mcp",
				Headers: []sdk.HttpHeader{{Name: "X-Auth", Value: headerSecret + "\r\nInjected: 1"}},
			}}},
			wantSubstr: "invalid value",
			secrets:    []string{headerSecret, "Injected"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := convertMCPServers(tc.servers)
			if err == nil {
				t.Fatalf("convertMCPServers() = %#v, want error", got)
			}
			if got != nil {
				t.Errorf("convertMCPServers() map = %#v on error, want nil", got)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
			for _, secret := range tc.secrets {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q leaks secret %q", err.Error(), secret)
				}
			}
		})
	}
}

func TestConvertMCPServersCopiesMutableData(t *testing.T) {
	args := []string{"--flag", "value"}
	env := []sdk.EnvVariable{{Name: "TOKEN", Value: "env-secret"}}
	headers := []sdk.HttpHeader{{Name: "X-Token", Value: "header-secret"}}
	servers := []sdk.McpServer{
		{Stdio: &sdk.McpServerStdio{Name: "local", Command: "mcp", Args: args, Env: env}},
		{Http: &sdk.McpServerHttpInline{Name: "remote", Url: "https://example.test/mcp", Headers: headers}},
	}

	first, err := convertMCPServers(servers)
	if err != nil {
		t.Fatalf("convertMCPServers() error = %v", err)
	}

	// Mutate the input declarations after conversion.
	args[0] = "mutated-arg"
	env[0].Value = "mutated-env"
	headers[0].Value = "mutated-header"

	if got := first["local"].Args; !reflect.DeepEqual(got, []string{"--flag", "value"}) {
		t.Errorf("stdio Args = %#v, want original values", got)
	}
	if got := first["local"].Env["TOKEN"]; got != "env-secret" {
		t.Errorf("stdio Env[TOKEN] = %q, want %q", got, "env-secret")
	}
	if got := first["remote"].Headers["X-Token"]; got != "header-secret" {
		t.Errorf("http Headers[X-Token] = %q, want %q", got, "header-secret")
	}

	// A second conversion must not share mutable structures with the first.
	second, err := convertMCPServers(servers)
	if err != nil {
		t.Fatalf("second convertMCPServers() error = %v", err)
	}
	first["local"].Args[0] = "changed"
	first["local"].Env["TOKEN"] = "changed"
	first["remote"].Headers["X-Token"] = "changed"

	if got := second["local"].Args[0]; got != "mutated-arg" {
		t.Errorf("second stdio Args[0] = %q, want %q after mutating first", got, "mutated-arg")
	}
	if got := second["local"].Env["TOKEN"]; got != "mutated-env" {
		t.Errorf("second stdio Env[TOKEN] = %q, want %q after mutating first", got, "mutated-env")
	}
	if got := second["remote"].Headers["X-Token"]; got != "mutated-header" {
		t.Errorf("second http Headers[X-Token] = %q, want %q after mutating first", got, "mutated-header")
	}
}
