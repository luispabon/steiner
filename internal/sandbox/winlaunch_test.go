package sandbox

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const launchTestSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestLaunchArgsRoundTrip(t *testing.T) {
	const (
		launcher = `C:\Program Files\Steiner\wxc-exec.exe`
		policy   = `C:\Users\luis\AppData\Local\Temp\steiner-mxc\policy.json`
	)
	tests := []struct {
		name      string
		args      []string
		want      launchArgs
		formatted []string
	}{
		{
			name: "ordinary desktop",
			args: []string{
				`--desktop`, `WinSta0\Steiner-1a2b`,
				`--parent`, "4321:133456789012345678",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`,
				`C:\Windows\System32\cmd.exe`, "/c", "echo hi",
			},
			want: launchArgs{
				Desktop:       `WinSta0\Steiner-1a2b`,
				ParentPID:     4321,
				ParentCreated: 133456789012345678,
				PolicySHA256:  launchTestSHA256,
				Argv: []string{
					launcher, policy, `--`,
					`C:\Windows\System32\cmd.exe`, "/c", "echo hi",
				},
			},
			formatted: []string{
				`--desktop`, `WinSta0\Steiner-1a2b`,
				`--parent`, "4321:133456789012345678",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`,
				`C:\Windows\System32\cmd.exe`, "/c", "echo hi",
			},
		},
		{
			name: "private station with inner std handles",
			args: []string{
				`--private-station`, `--inner`, `--std`, "276,280,284",
				`--parent`, "1:2",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`, "where.exe", "cmd",
			},
			want: launchArgs{
				PrivateStation: true,
				Inner:          true,
				StdHandles:     [3]uintptr{276, 280, 284},
				ParentPID:      1,
				ParentCreated:  2,
				PolicySHA256:   launchTestSHA256,
				Argv:           []string{launcher, policy, `--`, "where.exe", "cmd"},
			},
			formatted: []string{
				`--private-station`, `--inner`, `--std`, "276,280,284",
				`--parent`, "1:2",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`, "where.exe", "cmd",
			},
		},
		{
			name: "flags out of order, lowercase station, uppercase sha",
			args: []string{
				`--policy-sha256`, strings.ToUpper(launchTestSHA256),
				`--parent`, "0007:0009",
				`--desktop`, `winsta0\Default`,
				`--`, launcher, policy, `--`, "tool.exe",
			},
			want: launchArgs{
				Desktop:       `winsta0\Default`,
				ParentPID:     7,
				ParentCreated: 9,
				PolicySHA256:  launchTestSHA256,
				Argv:          []string{launcher, policy, `--`, "tool.exe"},
			},
			formatted: []string{
				`--desktop`, `winsta0\Default`,
				`--parent`, "7:9",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`, "tool.exe",
			},
		},
		{
			name: "payload preserved verbatim",
			args: []string{
				`--desktop`, `WinSta0\Console`,
				`--parent`, "42:43",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`,
				`C:\app.exe`, "", `--inner`, `--std`, "--std=1,2,3", "a b", `--`, `--desktop`, "=",
			},
			want: launchArgs{
				Desktop:       `WinSta0\Console`,
				ParentPID:     42,
				ParentCreated: 43,
				PolicySHA256:  launchTestSHA256,
				Argv: []string{
					launcher, policy, `--`,
					`C:\app.exe`, "", `--inner`, `--std`, "--std=1,2,3", "a b", `--`, `--desktop`, "=",
				},
			},
			formatted: []string{
				`--desktop`, `WinSta0\Console`,
				`--parent`, "42:43",
				`--policy-sha256`, launchTestSHA256,
				`--`, launcher, policy, `--`,
				`C:\app.exe`, "", `--inner`, `--std`, "--std=1,2,3", "a b", `--`, `--desktop`, "=",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := append([]string(nil), tt.args...)
			got, err := parseLaunchArgs(tt.args)
			if err != nil {
				t.Fatalf("parseLaunchArgs(%q) error: %v", tt.args, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseLaunchArgs(%q) = %#v, want %#v", tt.args, got, tt.want)
			}
			if !reflect.DeepEqual(tt.args, input) {
				t.Errorf("parseLaunchArgs mutated its input: %q, want %q", tt.args, input)
			}
			formatted := formatLaunchArgs(got)
			if !reflect.DeepEqual(formatted, tt.formatted) {
				t.Errorf("formatLaunchArgs(%#v) = %q, want %q", got, formatted, tt.formatted)
			}
			back, err := parseLaunchArgs(formatted)
			if err != nil {
				t.Fatalf("parseLaunchArgs(formatLaunchArgs(...)) error: %v", err)
			}
			if !reflect.DeepEqual(back, got) {
				t.Errorf("round trip changed launchArgs: %#v, want %#v", back, got)
			}
		})
	}
}

func TestLaunchArgsParseErrors(t *testing.T) {
	const (
		launcher = `C:\Program Files\Steiner\wxc-exec.exe`
		policy   = `C:\temp\policy.json`
	)
	suffix := []string{
		`--parent`, "7:9",
		`--policy-sha256`, launchTestSHA256,
		`--`, launcher, policy, `--`, "app.exe",
	}
	withMetadata := func(metadata ...string) []string {
		args := append([]string(nil), metadata...)
		return append(args, suffix...)
	}
	withPayload := func(payload ...string) []string {
		args := []string{`--desktop`, `WinSta0\Default`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256, `--`, launcher, policy, `--`}
		return append(args, payload...)
	}
	maxHandle := strconv.FormatUint(uint64(^uintptr(0)), 10)

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "no arguments", args: nil, want: `missing --desktop or --private-station`},
		{name: "desktop without value", args: []string{`--desktop`}, want: `--desktop needs a value`},
		{name: "policy without value", args: []string{`--desktop`, `WinSta0\a`, `--policy-sha256`}, want: `--policy-sha256 needs a value`},
		{name: "duplicate desktop", args: withMetadata(`--desktop`, `WinSta0\a`, `--desktop`, `WinSta0\b`), want: `duplicate --desktop`},
		{name: "duplicate parent", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "7:9"), want: `duplicate --parent`},
		{name: "duplicate inner", args: withMetadata(`--private-station`, `--inner`, `--inner`, `--std`, "1,2,3"), want: `duplicate --inner`},
		{name: "desktop and private station", args: withMetadata(`--desktop`, `WinSta0\a`, `--private-station`), want: `cannot be combined`},
		{name: "private station then desktop", args: withMetadata(`--private-station`, `--desktop`, `WinSta0\a`), want: `cannot be combined`},
		{name: "inner without std", args: withMetadata(`--private-station`, `--inner`), want: `--inner and --std must be given together`},
		{name: "std without inner", args: withMetadata(`--private-station`, `--std`, "1,2,3"), want: `--inner and --std must be given together`},
		{name: "inner on desktop path", args: withMetadata(`--desktop`, `WinSta0\a`, `--inner`, `--std`, "1,2,3"), want: `--inner requires --private-station`},
		{name: "missing parent", args: []string{`--desktop`, `WinSta0\a`, `--policy-sha256`, launchTestSHA256, `--`, launcher, policy, `--`, "app.exe"}, want: `missing --parent`},
		{name: "missing parent on private station", args: []string{`--private-station`, `--inner`, `--std`, "1,2,3", `--policy-sha256`, launchTestSHA256, `--`, launcher, policy, `--`, "app.exe"}, want: `missing --parent`},
		{name: "missing policy digest", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--`, launcher, policy, `--`, "app.exe"}, want: `missing --policy-sha256`},
		{name: "missing policy digest on private station", args: []string{`--private-station`, `--parent`, "7:9", `--`, launcher, policy, `--`, "app.exe"}, want: `missing --policy-sha256`},
		{name: "station only", args: []string{`--desktop`, "WinSta0"}, want: `is not WinSta0\<name>`},
		{name: "empty desktop name", args: []string{`--desktop`, `WinSta0\`}, want: `must name exactly one desktop`},
		{name: "two desktop names", args: []string{`--desktop`, `WinSta0\a\b`}, want: `must name exactly one desktop`},
		{name: "forward slash name", args: []string{`--desktop`, `WinSta0\a/b`}, want: `must name exactly one desktop`},
		{name: "foreign station", args: []string{`--desktop`, `Other\a`}, want: `is not WinSta0\<name>`},
		{name: "std not a triple", args: withMetadata(`--private-station`, `--inner`, `--std`, "1,2"), want: `must be 3 comma-separated decimals`},
		{name: "std four handles", args: withMetadata(`--private-station`, `--inner`, `--std`, "1,2,3,4"), want: `must be 3 comma-separated decimals`},
		{name: "std zero handle", args: withMetadata(`--private-station`, `--inner`, `--std`, "0,1,2"), want: `is not an inheritable handle`},
		{name: "std sentinel handle", args: withMetadata(`--private-station`, `--inner`, `--std`, "1,2,"+maxHandle), want: `is not an inheritable handle`},
		{name: "std negative handle", args: withMetadata(`--private-station`, `--inner`, `--std`, "-1,2,3"), want: `is not a decimal handle value`},
		{name: "std hex handle", args: withMetadata(`--private-station`, `--inner`, `--std`, "0x10,2,3"), want: `is not a decimal handle value`},
		{name: "std oversized handle", args: withMetadata(`--private-station`, `--inner`, `--std`, "1,2,99999999999999999999"), want: `is not a decimal handle value`},
		{name: "std duplicate handle", args: withMetadata(`--private-station`, `--inner`, `--std`, "4,5,4"), want: `duplicates an earlier handle`},
		{name: "std empty part", args: withMetadata(`--private-station`, `--inner`, `--std`, ",2,3"), want: `is not a decimal handle value`},
		{name: "parent without colon", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "7"), want: `is not <pid>:<creation FILETIME>`},
		{name: "parent empty pid", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, ":9"), want: `is not a decimal 32-bit value`},
		{name: "parent zero pid", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "0:9"), want: `parent pid must be nonzero`},
		{name: "parent zero creation", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "7:0"), want: `parent creation time must be nonzero`},
		{name: "parent pid overflow", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "4294967296:9"), want: `is not a decimal 32-bit value`},
		{name: "parent creation overflow", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "7:18446744073709551616"), want: `is not a decimal 64-bit FILETIME`},
		{name: "parent negative", args: withMetadata(`--desktop`, `WinSta0\a`, `--parent`, "-7:9"), want: `is not a decimal 32-bit value`},
		{name: "short sha", args: withMetadata(`--desktop`, `WinSta0\a`, `--policy-sha256`, launchTestSHA256[:63]), want: `is not 64 hex digits`},
		{name: "long sha", args: withMetadata(`--desktop`, `WinSta0\a`, `--policy-sha256`, launchTestSHA256+"0"), want: `is not 64 hex digits`},
		{name: "non hex sha", args: withMetadata(`--desktop`, `WinSta0\a`, `--policy-sha256`, strings.Repeat("g", 64)), want: `is not 64 hex digits`},
		{name: "unknown flag", args: withMetadata(`--desktop`, `WinSta0\a`, `--force`), want: `unknown launch argument "--force"`},
		{name: "missing separator", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256}, want: `missing "--" before the launcher path`},
		{name: "missing launcher", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256, `--`}, want: `missing launcher path after "--"`},
		{name: "missing policy", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256, `--`, launcher}, want: `missing policy path after launcher`},
		{name: "missing payload separator", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256, `--`, launcher, policy}, want: `missing "--" after policy path`},
		{name: "missing payload", args: withPayload(), want: `missing payload executable after "--"`},
		{name: "empty payload executable", args: withPayload(""), want: `payload executable is empty`},
		{name: "relative launcher", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256, `--`, "wxc-exec.exe", policy, `--`, "app.exe"}, want: `launcher path: path "wxc-exec.exe" is not an absolute drive or UNC path`},
		{name: "relative policy", args: []string{`--desktop`, `WinSta0\a`, `--parent`, "7:9", `--policy-sha256`, launchTestSHA256, `--`, launcher, "policy.json", `--`, "app.exe"}, want: `policy path: path "policy.json" is not an absolute drive or UNC path`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseLaunchArgs(tt.args)
			if err == nil {
				t.Fatalf("parseLaunchArgs(%q) = %#v, want an error containing %q", tt.args, got, tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("parseLaunchArgs(%q) error = %q, want it to contain %q", tt.args, err, tt.want)
			}
		})
	}
}

func TestLaunchArgsFormatCanonicalOrder(t *testing.T) {
	a := launchArgs{
		PrivateStation: true,
		Inner:          true,
		StdHandles:     [3]uintptr{10, 300, 4000},
		ParentPID:      0xffffffff,
		ParentCreated:  ^uint64(0),
		PolicySHA256:   launchTestSHA256,
		Argv:           []string{`C:\wxc\wxc-exec.exe`, `C:\wxc\policy.json`, `--`, `C:\app.exe`, "-x"},
	}
	want := []string{
		`--private-station`, `--inner`, `--std`, "10,300,4000",
		`--parent`, "4294967295:18446744073709551615",
		`--policy-sha256`, launchTestSHA256,
		`--`, `C:\wxc\wxc-exec.exe`, `C:\wxc\policy.json`, `--`, `C:\app.exe`, "-x",
	}
	if got := formatLaunchArgs(a); !reflect.DeepEqual(got, want) {
		t.Fatalf("formatLaunchArgs = %q, want %q", got, want)
	}
}
