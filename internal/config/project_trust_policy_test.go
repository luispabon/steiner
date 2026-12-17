package config

import (
	"strings"
	"testing"
)

func TestEnvTruthy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		value string
		want  bool
	}{
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{"TrUe", true},
		{"0", false},
		{"", false},
		{"yes", false},
		{"2", false},
		{" 1", false},
	}
	for _, tt := range tests {
		if got := EnvTruthy(tt.value); got != tt.want {
			t.Errorf("EnvTruthy(%q) = %v, want %v", tt.value, got, tt.want)
		}
	}
}

func TestResolveTrustDecision(t *testing.T) {
	t.Parallel()
	const untrustedError = "project /proj is not trusted; run steiner interactively in it once to trust it, or pass --trust-project-config / set STEINER_TRUST_PROJECT_CONFIG=1 for this run"
	tests := []struct {
		name    string
		insp    ProjectInspection
		opts    TrustResolutionOptions
		want    TrustDecision
		wantErr string
	}{
		{
			name: "stored trust wins over flag, env and dialog",
			insp: ProjectInspection{ProjectRoot: "/proj", Trusted: true},
			opts: TrustResolutionOptions{TrustFlag: true, EnvValue: "1", Interactive: true},
			want: TrustDecision{Source: TrustSourceStored},
		},
		{
			name: "flag wins over env and dialog",
			insp: ProjectInspection{ProjectRoot: "/proj"},
			opts: TrustResolutionOptions{TrustFlag: true, EnvValue: "1", Interactive: true},
			want: TrustDecision{Source: TrustSourceFlag},
		},
		{
			name: "env wins over dialog",
			insp: ProjectInspection{ProjectRoot: "/proj"},
			opts: TrustResolutionOptions{EnvValue: "TRUE", Interactive: true},
			want: TrustDecision{Source: TrustSourceEnv},
		},
		{
			name: "interactive requests the dialog",
			insp: ProjectInspection{ProjectRoot: "/proj"},
			opts: TrustResolutionOptions{EnvValue: "0", Interactive: true},
			want: TrustDecision{NeedsDialog: true},
		},
		{
			name:    "non-interactive untrusted errors",
			insp:    ProjectInspection{ProjectRoot: "/proj"},
			opts:    TrustResolutionOptions{EnvValue: "0"},
			wantErr: untrustedError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveTrustDecision(tt.insp, tt.opts)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("ResolveTrustDecision() error = %v, want %q", err, tt.wantErr)
				}
				if got != (TrustDecision{}) {
					t.Fatalf("ResolveTrustDecision() decision = %+v, want zero value on error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveTrustDecision() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("ResolveTrustDecision() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResolveTrustDecisionErrorNamesRootAndEscapeHatches(t *testing.T) {
	t.Parallel()
	_, err := ResolveTrustDecision(ProjectInspection{ProjectRoot: "/tmp/some-proj"}, TrustResolutionOptions{})
	if err == nil {
		t.Fatal("ResolveTrustDecision() error = nil, want untrusted error")
	}
	for _, want := range []string{"/tmp/some-proj", "--trust-project-config", TrustProjectConfigEnv} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want substring %q", err, want)
		}
	}
}
