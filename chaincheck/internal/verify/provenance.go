package verify

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/TripleAze/chainguard/chaincheck/internal/config"
	"github.com/TripleAze/chainguard/chaincheck/internal/registry"
	"github.com/TripleAze/chainguard/chaincheck/internal/report"
)

const (
	slsa02PredicateType = "https://slsa.dev/provenance/v0.2"
	slsa1PredicateType  = "https://slsa.dev/provenance/v1"
)

type slsaV1Predicate struct {
	BuildDefinition struct {
		BuildType          string `json:"buildType"`
		ExternalParameters struct {
			Workflow struct {
				Ref        string `json:"ref"`
				Repository string `json:"repository"`
				Path       string `json:"path"`
			} `json:"workflow"`
		} `json:"externalParameters"`
		ResolvedDependencies []struct {
			URI    string            `json:"uri"`
			Digest map[string]string `json:"digest"`
		} `json:"resolvedDependencies"`
	} `json:"buildDefinition"`
	RunDetails struct {
		Builder struct {
			ID string `json:"id"`
		} `json:"builder"`
		Metadata struct {
			InvocationID string `json:"invocationId"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

func VerifyProvenance(imageRef string, cfg config.Config) (report.ProvenanceResult, error) {
	ref, err := registry.ResolveToDigest(imageRef)
	if err != nil {
		return provenanceFailure("Could not resolve immutable image digest", err)
	}

	// SLSA provenance from GitHub's attest-build-provenance action is published
	// as an OCI referrer. Keep legacy Cosign attestations supported as well.
	var statements []AttestationStatement
	var sourceErrors []string
	for _, discover := range []func(string, config.Config) ([]AttestationStatement, error){verifyAttestation, verifyOCIReferrerAttestation} {
		found, discoverErr := discover(ref, cfg)
		if discoverErr != nil {
			sourceErrors = append(sourceErrors, discoverErr.Error())
			continue
		}
		statements = append(statements, found...)
	}

	var selected *AttestationStatement
	for i := range statements {
		stmt := &statements[i]
		if stmt.PredicateType != slsa02PredicateType && stmt.PredicateType != slsa1PredicateType {
			continue
		}
		if selected != nil && string(selected.Predicate) != string(stmt.Predicate) {
			return provenanceFailure("Multiple distinct SLSA provenance statements are ambiguous", fmt.Errorf("ambiguous provenance evidence"))
		}
		selected = stmt
	}
	if selected == nil {
		message := "No verified SLSA provenance attestation found in legacy attestations or OCI referrers"
		if len(sourceErrors) > 0 {
			message += ": " + strings.Join(sourceErrors, "; ")
		}
		return provenanceFailure(message, fmt.Errorf("no verified SLSA provenance attestation found"))
	}

	result, err := parseSLSAProvenance(*selected, cfg)
	if err != nil {
		return provenanceFailure("Invalid SLSA provenance predicate", err)
	}
	result.CheckResult = report.CheckResult{Passed: true, Message: "Verified SLSA provenance subject, signature, and predicate"}
	return result, nil
}

func parseSLSAProvenance(statement AttestationStatement, cfg config.Config) (report.ProvenanceResult, error) {
	var result report.ProvenanceResult
	if statement.PredicateType == slsa1PredicateType {
		var predicate slsaV1Predicate
		if err := json.Unmarshal(statement.Predicate, &predicate); err != nil {
			return result, fmt.Errorf("decode SLSA v1 predicate: %w", err)
		}
		workflow := predicate.BuildDefinition.ExternalParameters.Workflow
		if predicate.BuildDefinition.BuildType == "" || workflow.Ref == "" || workflow.Repository == "" || workflow.Path == "" || predicate.RunDetails.Builder.ID == "" || predicate.RunDetails.Metadata.InvocationID == "" {
			return result, fmt.Errorf("SLSA v1 provenance is missing required build, workflow, builder, or invocation fields")
		}
		repo, err := githubRepository(workflow.Repository)
		if err != nil {
			return result, fmt.Errorf("invalid SLSA v1 source repository: %w", err)
		}
		if cfg.CertIdentity != "" {
			identityPattern, err := regexp.Compile(cfg.CertIdentity)
			if err != nil {
				return result, fmt.Errorf("invalid certificate identity expression: %w", err)
			}
			if !identityPattern.MatchString(predicate.RunDetails.Builder.ID) {
				return result, fmt.Errorf("provenance builder identity does not match configured certificate identity")
			}
		}
		result = report.ProvenanceResult{
			BuilderID:  predicate.RunDetails.Builder.ID,
			SourceRepo: repo,
			SourceRef:  strings.TrimPrefix(strings.TrimPrefix(workflow.Ref, "refs/heads/"), "refs/tags/"),
			RunID:      predicate.RunDetails.Metadata.InvocationID,
			SLSALevel:  3,
		}
		for _, dependency := range predicate.BuildDefinition.ResolvedDependencies {
			if strings.HasSuffix(dependency.URI, ".git") || strings.Contains(dependency.URI, "github.com/") {
				result.SourceCommit = firstDigest(dependency.Digest)
				if result.SourceCommit != "" {
					if len(result.SourceCommit) > 7 {
						result.SourceCommit = result.SourceCommit[:7]
					}
					break
				}
			}
		}
	} else {
		// Legacy v0.2 statements are kept parseable. Required structure is still
		// checked before they can be reported as valid.
		var predicate struct {
			BuildType string `json:"buildType"`
			Builder   struct {
				ID string `json:"id"`
			} `json:"builder"`
			Invocation struct {
				ConfigSource struct {
					URI    string            `json:"uri"`
					Digest map[string]string `json:"digest"`
				} `json:"configSource"`
				Environment struct {
					Ref string `json:"github_ref"`
				} `json:"environment"`
			} `json:"invocation"`
			Materials []struct {
				URI    string            `json:"uri"`
				Digest map[string]string `json:"digest"`
			} `json:"materials"`
		}
		if err := json.Unmarshal(statement.Predicate, &predicate); err != nil {
			return result, fmt.Errorf("decode SLSA v0.2 predicate: %w", err)
		}
		if predicate.BuildType == "" || predicate.Builder.ID == "" || predicate.Invocation.ConfigSource.URI == "" || len(predicate.Materials) == 0 {
			return result, fmt.Errorf("SLSA v0.2 provenance is missing required fields")
		}
		result.BuilderID = predicate.Builder.ID
		result.SourceRepo = strings.TrimPrefix(predicate.Invocation.ConfigSource.URI, "git+")
		result.SourceRef = strings.TrimPrefix(strings.TrimPrefix(predicate.Invocation.Environment.Ref, "refs/heads/"), "refs/tags/")
		result.SourceCommit = firstDigest(predicate.Materials[0].Digest)
		if len(result.SourceCommit) > 7 {
			result.SourceCommit = result.SourceCommit[:7]
		}
		result.SLSALevel = 2
	}
	return result, nil
}

func provenanceFailure(message string, err error) (report.ProvenanceResult, error) {
	return report.ProvenanceResult{CheckResult: report.CheckResult{Passed: false, Message: message}}, err
}

func firstDigest(digests map[string]string) string {
	for _, algorithm := range []string{"gitCommit", "sha1", "sha256"} {
		if value := digests[algorithm]; value != "" {
			return value
		}
	}
	return ""
}

func githubRepository(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host != "github.com" || len(strings.Split(strings.Trim(u.Path, "/"), "/")) < 2 {
		return "", fmt.Errorf("unexpected repository URL %q", value)
	}
	return strings.TrimSuffix(value, ".git"), nil
}
