package cmd

import (
	"testing"

	"github.com/TripleAze/chainguard/chaincheck/internal/report"
)

func TestFailOnCriticalUpdatesVulnerabilityAndOverallResult(t *testing.T) {
	result := report.InspectResult{
		Signature:  report.CheckResult{Passed: true},
		SBOM:       report.SBOMResult{CheckResult: report.CheckResult{Passed: true}},
		Provenance: report.ProvenanceResult{CheckResult: report.CheckResult{Passed: true}},
		VulnScan:   report.VulnResult{CheckResult: report.CheckResult{Passed: true}, Summary: report.VulnSummary{Critical: 1}},
	}
	passed, err := applyFailOn(&result, "critical")
	if err != nil {
		t.Fatal(err)
	}
	if passed || result.Passed || result.Overall != "FAIL" || result.VulnScan.Passed || result.VulnScan.Message == "" {
		t.Fatalf("critical finding did not fail result: %#v", result)
	}
}

func TestFailOnCriticalPassesNonCriticalFindings(t *testing.T) {
	result := report.InspectResult{
		Signature:  report.CheckResult{Passed: true},
		SBOM:       report.SBOMResult{CheckResult: report.CheckResult{Passed: true}},
		Provenance: report.ProvenanceResult{CheckResult: report.CheckResult{Passed: true}},
		VulnScan:   report.VulnResult{CheckResult: report.CheckResult{Passed: true}, Summary: report.VulnSummary{High: 1}},
	}
	passed, err := applyFailOn(&result, "critical")
	if err != nil || !passed || !result.VulnScan.Passed {
		t.Fatalf("non-critical result should pass threshold: passed=%v err=%v result=%#v", passed, err, result)
	}
}

func TestFailOnCriticalDoesNotMaskInvalidEvidence(t *testing.T) {
	result := report.InspectResult{Signature: report.CheckResult{Passed: true}, SBOM: report.SBOMResult{CheckResult: report.CheckResult{Passed: true}}, Provenance: report.ProvenanceResult{CheckResult: report.CheckResult{Passed: true}}, VulnScan: report.VulnResult{CheckResult: report.CheckResult{Passed: false, Message: "malformed evidence"}}}
	passed, err := applyFailOn(&result, "critical")
	if err != nil || passed || result.Passed {
		t.Fatalf("invalid evidence must fail: passed=%v err=%v", passed, err)
	}
}

func TestUnknownFailOnPolicyRejected(t *testing.T) {
	if _, err := applyFailOn(&report.InspectResult{}, "high"); err == nil {
		t.Fatal("unknown fail-on policy passed")
	}
}
