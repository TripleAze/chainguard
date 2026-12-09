package verify

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TripleAze/chainguard/chaincheck/internal/config"
	"github.com/TripleAze/chainguard/chaincheck/internal/report"
)

const (
	spdxPredicateType       = "https://spdx.dev/Document"
	platformAnnotationStart = "chaincheck.platform="
)

type spdxDocument struct {
	SPDXVersion       string `json:"spdxVersion"`
	SPDXID            string `json:"SPDXID"`
	Name              string `json:"name"`
	DataLicense       string `json:"dataLicense"`
	DocumentNamespace string `json:"documentNamespace"`
	CreationInfo      struct {
		Created  string   `json:"created"`
		Creators []string `json:"creators"`
	} `json:"creationInfo"`
	Packages    []json.RawMessage `json:"packages"`
	Annotations []struct {
		AnnotationType string `json:"annotationType"`
		Annotator      string `json:"annotator"`
		AnnotationDate string `json:"annotationDate"`
		Comment        string `json:"comment"`
	} `json:"annotations"`
}

type parsedSPDX struct {
	PackageCount int
	Version      string
	Platform     string
}

func VerifySBOM(imageRef string, cfg config.Config) (report.SBOMResult, error) {
	fail := func(message string, err error) (report.SBOMResult, error) {
		return report.SBOMResult{CheckResult: report.CheckResult{Passed: false, Message: message}}, err
	}
	byPlatform, children, err := verifiedPlatformAttestations(imageRef, cfg, spdxPredicateType, sbomPlatform)
	if err != nil {
		return fail(fmt.Sprintf("Failed to verify child-manifest SBOM attestations: %v", err), err)
	}

	result := report.SBOMResult{Format: "spdx-json", Platforms: make([]report.PlatformEvidence, 0, len(children))}
	for _, child := range children {
		evidence, err := parseSPDX(byPlatform[child.Platform].Statement.Predicate)
		if err != nil {
			return fail(fmt.Sprintf("Malformed SPDX evidence: %v", err), err)
		}
		result.PackageCount += evidence.PackageCount
		if result.SPDXVersion == "" {
			result.SPDXVersion = evidence.Version
		}
		result.Platforms = append(result.Platforms, report.PlatformEvidence{Platform: child.Platform, Digest: child.Digest, Passed: true, Message: "SPDX attestation subject matches child manifest"})
	}
	result.CheckResult = report.CheckResult{Passed: true, Message: "Verified child-manifest SBOM evidence for all image platforms"}
	return result, nil
}

func parseSPDX(raw json.RawMessage) (parsedSPDX, error) {
	var document spdxDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		return parsedSPDX{}, fmt.Errorf("decode SPDX JSON: %w", err)
	}
	if !strings.HasPrefix(document.SPDXVersion, "SPDX-2.") || document.SPDXID != "SPDXRef-DOCUMENT" || document.Name == "" || document.DataLicense == "" || document.DocumentNamespace == "" {
		return parsedSPDX{}, fmt.Errorf("missing required SPDX document metadata")
	}
	if _, err := time.Parse(time.RFC3339, document.CreationInfo.Created); err != nil {
		return parsedSPDX{}, fmt.Errorf("invalid SPDX creationInfo.created: %w", err)
	}
	if len(document.CreationInfo.Creators) == 0 || document.Packages == nil {
		return parsedSPDX{}, fmt.Errorf("SPDX document is missing creators or packages")
	}

	packageCount := 0
	for i, rawPackage := range document.Packages {
		var pkg struct {
			SPDXID                string `json:"SPDXID"`
			Name                  string `json:"name"`
			PrimaryPackagePurpose string `json:"primaryPackagePurpose"`
		}
		if err := json.Unmarshal(rawPackage, &pkg); err != nil {
			return parsedSPDX{}, fmt.Errorf("decode package %d: %w", i, err)
		}
		if pkg.SPDXID == "" || pkg.Name == "" {
			return parsedSPDX{}, fmt.Errorf("package %d is missing SPDXID or name", i)
		}
		if pkg.PrimaryPackagePurpose != "CONTAINER" {
			packageCount++
		}
	}

	platform := ""
	for _, annotation := range document.Annotations {
		if !strings.HasPrefix(annotation.Comment, platformAnnotationStart) {
			continue
		}
		if platform != "" {
			return parsedSPDX{}, fmt.Errorf("multiple platform annotations are ambiguous")
		}
		if annotation.AnnotationType != "OTHER" || annotation.Annotator == "" {
			return parsedSPDX{}, fmt.Errorf("invalid platform annotation metadata")
		}
		if _, err := time.Parse(time.RFC3339, annotation.AnnotationDate); err != nil {
			return parsedSPDX{}, fmt.Errorf("invalid platform annotation date: %w", err)
		}
		platform = strings.TrimPrefix(annotation.Comment, platformAnnotationStart)
		if !validPlatform(platform) {
			return parsedSPDX{}, fmt.Errorf("invalid platform marker %q", platform)
		}
	}
	return parsedSPDX{PackageCount: packageCount, Version: strings.TrimPrefix(document.SPDXVersion, "SPDX-"), Platform: platform}, nil
}

func validPlatform(platform string) bool {
	parts := strings.Split(platform, "/")
	return len(parts) == 2 && parts[0] == "linux" && (parts[1] == "amd64" || parts[1] == "arm64")
}
