package sandbox

import "testing"

func TestActiveNotice(t *testing.T) {
	tests := []struct {
		name             string
		goos             string
		dockerRestricted bool
		want             string
	}{
		{
			name: "linux has no notice",
			goos: "linux",
		},
		{
			name: "darwin has no notice",
			goos: "darwin",
		},
		{
			name: "windows discloses the diagnostic scope and the docker limit",
			goos: "windows",
			want: "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows Docker access is not restricted on Windows.",
		},
		{
			name:             "windows with docker allowed omits the limit",
			goos:             "windows",
			dockerRestricted: true,
			want:             "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ActiveNotice(tt.goos, tt.dockerRestricted); got != tt.want {
				t.Fatalf("ActiveNotice(%q, %v) = %q, want %q", tt.goos, tt.dockerRestricted, got, tt.want)
			}
		})
	}
}
