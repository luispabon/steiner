package oneshot

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAssembleFinalReportSandboxStatus(t *testing.T) {
	const unavailableDetail = "sandbox unavailable: bubblewrap prerequisite missing"
	for _, test := range []struct {
		name   string
		status string
		detail string
	}{
		{name: "active", status: "active"},
		{name: "bypassed", status: "bypassed"},
		{name: "unavailable", status: "unavailable", detail: unavailableDetail},
	} {
		t.Run(test.name, func(t *testing.T) {
			report := AssembleFinalReport(Manifest{}, GitSnapshot{}, ReviewOutcome{
				Passed:        false,
				SandboxStatus: test.status,
				SandboxDetail: test.detail,
			})
			if report.SandboxStatus != test.status || report.SandboxDetail != test.detail {
				t.Fatalf("report sandbox = (%q, %q), want (%q, %q)", report.SandboxStatus, report.SandboxDetail, test.status, test.detail)
			}
			if report.Failure == nil {
				t.Fatal("Failure = nil, want failure report")
			}
			if report.Failure.SandboxStatus != test.status || report.Failure.SandboxDetail != test.detail {
				t.Fatalf("failure sandbox = (%q, %q), want (%q, %q)", report.Failure.SandboxStatus, report.Failure.SandboxDetail, test.status, test.detail)
			}
			data, err := json.Marshal(report)
			if err != nil {
				t.Fatalf("Marshal report: %v", err)
			}
			if !strings.Contains(string(data), `"sandbox_status":"`+test.status+`"`) {
				t.Fatalf("serialized report %s omits sandbox status", data)
			}
			if test.detail != "" && !strings.Contains(string(data), test.detail) {
				t.Fatalf("serialized report %s omits exact sandbox detail %q", data, test.detail)
			}
		})
	}
}

func TestAssembleFinalReportOmitsUnsetSandboxStatus(t *testing.T) {
	report := AssembleFinalReport(Manifest{}, GitSnapshot{}, ReviewOutcome{Passed: true})
	if report.SandboxStatus != "" || report.SandboxDetail != "" {
		t.Fatalf("report sandbox = (%q, %q), want empty", report.SandboxStatus, report.SandboxDetail)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("Marshal report: %v", err)
	}
	if strings.Contains(string(data), "sandbox_status") || strings.Contains(string(data), "sandbox_detail") {
		t.Fatalf("serialized report includes unset sandbox fields: %s", data)
	}
}
