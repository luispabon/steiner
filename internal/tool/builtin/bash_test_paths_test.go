package builtin

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func bashPath(t *testing.T, path string) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return path
	}
	path = filepath.ToSlash(path)
	if len(path) >= 3 && path[1] == ':' && path[2] == '/' {
		return "/" + strings.ToLower(path[:1]) + path[2:]
	}
	return path
}

func bashPwdCommand() string {
	if runtime.GOOS == "windows" {
		return `cygpath -w "$PWD"`
	}
	return "pwd"
}
