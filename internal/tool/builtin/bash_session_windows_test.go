//go:build windows

package builtin

import (
	"context"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestBashSessionDiscoveredGitEnvironmentReachesWrapperOnStartAndRestart(t *testing.T) {
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("Git Bash unavailable: %v", err)
	}
	if launch.Path == "" || launch.Env == nil {
		t.Fatal("discovered Git Bash launch is missing its executable or explicit environment")
	}
	path, ok := envLookup(launch.Env, "PATH")
	if !ok || !strings.Contains(strings.ToLower(strings.ReplaceAll(path, "/", `\`)), `\usr\bin`) {
		t.Fatal("discovered Git Bash environment PATH is missing usr\\bin")
	}
	for _, key := range []string{"BASH_ENV", "ENV"} {
		if _, ok := envLookup(launch.Env, key); ok {
			t.Fatalf("discovered Git Bash environment retained startup variable %s", key)
		}
	}

	session := NewBashSession()
	session.BashPath = launch.Path
	var environments [][]string
	session.CommandWrapper = func(cmd *exec.Cmd) (*exec.Cmd, error) {
		environments = append(environments, append([]string(nil), cmd.Env...))
		return cmd, nil
	}
	if err := session.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := session.Restart(context.Background()); err != nil {
		_ = session.Close()
		t.Fatalf("Restart: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(environments) != 2 || !reflect.DeepEqual(environments[0], launch.Env) || !reflect.DeepEqual(environments[1], launch.Env) {
		t.Fatal("wrapper environment did not match the discovered Git Bash environment on start and restart")
	}
	for _, env := range environments {
		path, ok := envLookup(env, "PATH")
		if !ok || !strings.Contains(strings.ToLower(strings.ReplaceAll(path, "/", `\`)), `\usr\bin`) {
			t.Fatal("wrapper environment PATH is missing usr\\bin")
		}
		for _, key := range []string{"BASH_ENV", "ENV"} {
			if _, ok := envLookup(env, key); ok {
				t.Fatalf("wrapper environment retained startup variable %s", key)
			}
		}
	}
}
