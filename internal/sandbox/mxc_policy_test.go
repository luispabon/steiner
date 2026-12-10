package sandbox

import (
	"encoding/json"
	"strings"
	"testing"
)

const wantMXCPolicyGolden = `{
  "version": "1.0.0",
  "containment": "processcontainer",
  "lifecycle": {
    "destroyOnExit": true
  },
  "process": {
    "cwd": "C:\\work\\proj",
    "env": [
      "SYSTEMROOT=C:\\Windows",
      "PATH=C:\\Windows\\System32"
    ],
    "inheritDefaultEnv": false
  },
  "filesystem": {
    "readwritePaths": [
      "C:\\work\\proj",
      "C:\\work\\proj\\.steiner\\home"
    ],
    "readonlyPaths": [
      "C:\\",
      "C:\\Windows"
    ],
    "deniedPaths": []
  },
  "network": {
    "egress": {
      "default": "allow"
    },
    "ingress": {
      "default": "deny",
      "hostLoopback": "allow"
    }
  },
  "ui": {
    "disable": false
  },
  "processContainer": {
    "leastPrivilege": false,
    "capabilities": [
      "internetClient"
    ]
  }
}
`

func TestBuildMXCPolicyGolden(t *testing.T) {
	got, err := buildMXCPolicy(mxcPolicyInput{
		Cwd:       `C:\work\proj`,
		Env:       []string{`SYSTEMROOT=C:\Windows`, `PATH=C:\Windows\System32`},
		ReadWrite: []string{`C:/work/proj/.steiner/home/`, `C:\work\proj`, `C:\Work\Proj`},
		ReadOnly:  []string{`C:\Windows`, `C:\`},
	})
	if err != nil {
		t.Fatalf("buildMXCPolicy: %v", err)
	}
	if string(got) != wantMXCPolicyGolden {
		t.Errorf("policy mismatch\n got:\n%s\nwant:\n%s", got, wantMXCPolicyGolden)
	}
	if strings.Contains(string(got), "timeout") {
		t.Errorf("policy must not set a timeout:\n%s", got)
	}
	var decoded mxcPolicy
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	if decoded.Filesystem.Denied == nil || len(decoded.Filesystem.Denied) != 0 {
		t.Errorf("deniedPaths must be an empty, non-nil list: %#v", decoded.Filesystem.Denied)
	}
}

func TestBuildMXCPolicyEmptyEnvAndGrants(t *testing.T) {
	got, err := buildMXCPolicy(mxcPolicyInput{Cwd: `\\server\share\proj`})
	if err != nil {
		t.Fatalf("buildMXCPolicy: %v", err)
	}
	for _, want := range []string{`"cwd": "\\\\server\\share\\proj"`, `"env": []`, `"readwritePaths": []`, `"readonlyPaths": []`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("policy missing %s:\n%s", want, got)
		}
	}
}

func TestBuildMXCPolicyErrors(t *testing.T) {
	valid := mxcPolicyInput{Cwd: `C:\work`, ReadWrite: []string{`C:\work`}}
	tests := []struct {
		name  string
		input mxcPolicyInput
		want  string
	}{
		{"empty cwd", mxcPolicyInput{}, "mxc policy cwd: path is empty"},
		{"relative cwd", mxcPolicyInput{Cwd: `proj\sub`}, "mxc policy cwd: path"},
		{"drive relative cwd", mxcPolicyInput{Cwd: `C:proj`}, "mxc policy cwd: path"},
		{"incomplete unc cwd", mxcPolicyInput{Cwd: `\\server`}, "mxc policy cwd: path"},
		{"empty readwrite entry", mxcPolicyInput{Cwd: `C:\work`, ReadWrite: []string{""}}, "mxc policy readwrite path: path is empty"},
		{"relative readwrite", mxcPolicyInput{Cwd: `C:\work`, ReadWrite: []string{`..\escape`}}, "mxc policy readwrite path"},
		{"relative readonly", mxcPolicyInput{Cwd: `C:\work`, ReadOnly: []string{`sub`}}, "mxc policy readonly path"},
		{"same path both lists", mxcPolicyInput{Cwd: `C:\work`, ReadWrite: []string{`C:\work`}, ReadOnly: []string{`C:\work`}}, "is both readwrite and readonly"},
		{"case and separator variant in both lists", mxcPolicyInput{Cwd: `C:\work`, ReadWrite: []string{`C:\work\proj`}, ReadOnly: []string{`c:/WORK/proj/`}}, "is both readwrite and readonly"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := buildMXCPolicy(test.input)
			if err == nil {
				t.Fatalf("expected an error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error %q does not contain %q", err, test.want)
			}
		})
	}
	if _, err := buildMXCPolicy(valid); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
}

func TestWindowsVolumeRoot(t *testing.T) {
	tests := []struct {
		path string
		want string
		ok   bool
	}{
		{`C:\work\proj`, `C:\`, true},
		{`c:/work`, `c:\`, true},
		{`C:\`, `C:\`, true},
		{`\\server\share\dir\file`, `\\server\share\`, true},
		{`\\server\share`, `\\server\share\`, true},
		{`\\server\share\`, `\\server\share\`, true},
		{`\\?\C:\work`, `\\?\C:\`, true},
		{`\\?\UNC\server\share\x`, `\\?\UNC\server\share\`, true},
		{`\\server`, "", false},
		{`\\`, "", false},
		{`C:`, "", false},
		{`C:work`, "", false},
		{`work\proj`, "", false},
		{`\work`, "", false},
		{"", "", false},
	}
	for _, test := range tests {
		got, ok := windowsVolumeRoot(test.path)
		if ok != test.ok || got != test.want {
			t.Errorf("windowsVolumeRoot(%q) = %q, %v; want %q, %v", test.path, got, ok, test.want, test.ok)
		}
	}
}
