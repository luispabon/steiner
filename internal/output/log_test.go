package output

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestParseLevel(t *testing.T) {
	tests := []struct {
		input string
		want  slog.Level
	}{
		{"trace", slog.Level(-8)},
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		{"unknown", slog.LevelInfo},
		{"INFO", slog.LevelInfo},
		{"  info  ", slog.LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := parseLevel(tt.input)
			if got != tt.want {
				t.Errorf("parseLevel(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestSlogPath(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty input", input: "", want: ""},
		{name: "whitespace only", input: "   ", want: ""},
		{name: "with .log extension", input: "foo.log", want: "foo.slog"},
		{name: "absolute path with .log extension", input: "/tmp/session.log", want: "/tmp/session.slog"},
		{name: "no extension", input: "myfile", want: "myfile.slog"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SlogPath(tt.input)
			if got != tt.want {
				t.Errorf("SlogPath(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestConfigureLogger(t *testing.T) {
	tests := []struct {
		name      string
		level     string
		wantDebug bool
		wantInfo  bool
	}{
		{name: "debug level emits debug", level: "debug", wantDebug: true},
		{name: "info level drops debug", level: "info", wantInfo: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			ConfigureLogger(&buf, tt.level)

			slog.Debug("debug message")
			slog.Info("info message")

			got := buf.String()
			if tt.wantDebug && !strings.Contains(got, "debug message") {
				t.Fatalf("expected debug message in output, got %q", got)
			}
			if tt.wantInfo {
				if strings.Contains(got, "debug message") {
					t.Fatalf("expected debug message to be dropped at info level, got %q", got)
				}
				if !strings.Contains(got, "info message") {
					t.Fatalf("expected info message in output, got %q", got)
				}
			}
		})
	}
}

func TestConfigureLoggerDiscard(t *testing.T) {
	var first bytes.Buffer
	ConfigureLogger(&first, "debug")
	slog.Debug("goes to first")
	if !strings.Contains(first.String(), "goes to first") {
		t.Fatalf("expected message in first buffer, got %q", first.String())
	}

	var second bytes.Buffer
	ConfigureLogger(&second, "debug")
	slog.Log(context.Background(), slog.LevelDebug, "goes to second")
	if strings.Contains(first.String(), "goes to second") {
		t.Fatalf("logger was not reconfigured away from first")
	}
	if !strings.Contains(second.String(), "goes to second") {
		t.Fatalf("expected message in second buffer, got %q", second.String())
	}
}
