package verify

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TripleAze/chainguard/chaincheck/internal/config"
	"github.com/TripleAze/chainguard/chaincheck/internal/report"
)

// Cosign's built-in "vuln" predicate decodes into CosignVulnPredicate, whose
// schema has no platform field. Use a versioned custom predicate URI so
// platform attribution remains inside the signed predicate instead of being
// silently discarded during Cosign statement generation.
const vulnPredicateType = "https://github.com/TripleAze/chainguard/attestations/grype-platform/v1"

type workflowVulnPredicate struct {
	Invocation struct {
		URI       string `json:"uri"`
		EventID   string `json:"event_id"`
		BuilderID string `json:"builder.id"`
	} `json:"invocation"`
	Scanner struct {
		URI     string `json:"uri"`
		Version string `json:"version"`
		DB      struct {
			URI     string `json:"uri"`
			Version string `json:"version"`
		} `json:"db"`
		Result json.RawMessage `json:"result"`
	} `json:"scanner"`
	Metadata struct {
		ScanStartedOn  string `json:"scanStartedOn"`
		ScanFinishedOn string `json:"scanFinishedOn"`
	} `json:"metadata"`
	Platform struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}

type workflowVulnMatch struct {
	Vulnerability struct {
		ID         string `json:"id"`
		Severity   string `json:"severity"`
		DataSource string `json:"dataSource"`
	} `json:"vulnerability"`
	Artifact struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"artifact"`
}

type parsedVuln struct {
	Platform string
	Scanner  workflowVulnPredicate
	Summary  report.VulnSummary
	Findings []report.VulnFinding
	DBBuilt  string
}

func VerifyVuln(imageRef string, cfg config.Config) (report.VulnResult, error) {
	fail := func(message string, err error) (report.VulnResult, error) {
		return report.VulnResult{CheckResult: report.CheckResult{Passed: false, Message: message}}, err
	}
	byPlatform, children, err := verifiedPlatformAttestations(imageRef, cfg, vulnPredicateType, vulnPlatform)
	if err != nil {
		return fail(fmt.Sprintf("Failed to verify child-manifest vulnerability attestations: %v", err), err)
	}

	result := report.VulnResult{Platforms: make([]report.PlatformEvidence, 0, len(children))}
	for _, child := range children {
		evidence, err := parseVulnPredicate(byPlatform[child.Platform].Statement.Predicate)
		if err != nil {
			return fail(fmt.Sprintf("Malformed vulnerability evidence: %v", err), err)
		}
		result.Platforms = append(result.Platforms, report.PlatformEvidence{Platform: child.Platform, Digest: child.Digest, Passed: true, Message: "Grype attestation subject matches child manifest"})
		result.Scanner = evidence.Scanner.Scanner.URI
		result.ScannerVersion = evidence.Scanner.Scanner.Version
		if result.DBBuiltAt == "" {
			result.DBBuiltAt = evidence.DBBuilt
		}
		result.Summary.Critical += evidence.Summary.Critical
		result.Summary.High += evidence.Summary.High
		result.Summary.Medium += evidence.Summary.Medium
		result.Summary.Low += evidence.Summary.Low
		result.Findings = append(result.Findings, evidence.Findings...)
	}
	result.CheckResult = report.CheckResult{Passed: true, Message: "Verified child-manifest vulnerability evidence for all image platforms"}
	return result, nil
}

func parseVulnPredicate(raw json.RawMessage) (parsedVuln, error) {
	var predicate workflowVulnPredicate
	if err := json.Unmarshal(raw, &predicate); err != nil {
		return parsedVuln{}, fmt.Errorf("decode Grype predicate: %w", err)
	}
	if !strings.HasPrefix(predicate.Scanner.URI, "https://github.com/anchore/grype") || predicate.Scanner.Version == "" || predicate.Scanner.DB.Version == "" {
		return parsedVuln{}, fmt.Errorf("missing or unrecognized Grype scanner metadata")
	}
	if predicate.Invocation.URI == "" || predicate.Invocation.EventID == "" || predicate.Invocation.BuilderID == "" {
		return parsedVuln{}, fmt.Errorf("missing workflow invocation metadata")
	}
	started, err := time.Parse(time.RFC3339, predicate.Metadata.ScanStartedOn)
	if err != nil {
		return parsedVuln{}, fmt.Errorf("invalid scanStartedOn timestamp: %w", err)
	}
	finished, err := time.Parse(time.RFC3339, predicate.Metadata.ScanFinishedOn)
	if err != nil || finished.Before(started) {
		return parsedVuln{}, fmt.Errorf("invalid scanFinishedOn timestamp")
	}

	var matches []workflowVulnMatch
	if len(predicate.Scanner.Result) == 0 || string(predicate.Scanner.Result) == "null" {
		return parsedVuln{}, fmt.Errorf("scanner.result is missing")
	}
	if err := json.Unmarshal(predicate.Scanner.Result, &matches); err != nil || matches == nil {
		return parsedVuln{}, fmt.Errorf("scanner.result must be a Grype match array")
	}
	parsed := parsedVuln{Scanner: predicate, DBBuilt: started.Format(time.RFC3339)}
	for i, match := range matches {
		severity := strings.ToUpper(strings.TrimSpace(match.Vulnerability.Severity))
		if severity == "" || match.Vulnerability.ID == "" || match.Artifact.Name == "" || match.Artifact.Version == "" {
			return parsedVuln{}, fmt.Errorf("Grype match %d is missing vulnerability or artifact fields", i)
		}
		finding := report.VulnFinding{
			ID: match.Vulnerability.ID, Severity: severity, Package: match.Artifact.Name,
			Version: match.Artifact.Version, DataSource: match.Vulnerability.DataSource,
		}
		parsed.Findings = append(parsed.Findings, finding)
		switch severity {
		case "CRITICAL":
			parsed.Summary.Critical++
		case "HIGH":
			parsed.Summary.High++
		case "MEDIUM":
			parsed.Summary.Medium++
		case "LOW":
			parsed.Summary.Low++
		}
	}

	if predicate.Platform.OS != "" || predicate.Platform.Architecture != "" {
		if predicate.Platform.OS == "linux" && (predicate.Platform.Architecture == "amd64" || predicate.Platform.Architecture == "arm64") {
			parsed.Platform = predicate.Platform.OS + "/" + predicate.Platform.Architecture
		} else {
			return parsedVuln{}, fmt.Errorf("invalid or unsupported platform metadata")
		}
	}
	return parsed, nil
}
