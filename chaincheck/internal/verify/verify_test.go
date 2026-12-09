package verify

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/TripleAze/chainguard/chaincheck/internal/config"
	"github.com/TripleAze/chainguard/chaincheck/internal/registry"
	cosignattestation "github.com/sigstore/cosign/v2/pkg/cosign/attestation"
)

func fixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestExplicitCertificateIdentityReplacesDefaults(t *testing.T) {
	cfg := config.Default()
	cfg.CertIdentity = "https://github.com/TripleAze/chainguard/.github/workflows/build-dashboard.yml@refs/heads/main"
	cfg.CertOIDCIssuer = "https://token.actions.githubusercontent.com"
	ids := identitiesForConfig(cfg)
	if len(ids) != 1 {
		t.Fatalf("got %d identities, want exactly one explicit identity", len(ids))
	}
	if ids[0].SubjectRegExp != cfg.CertIdentity || ids[0].Issuer != cfg.CertOIDCIssuer {
		t.Fatalf("explicit identity not selected: %#v", ids[0])
	}
}

func TestWorkflowGeneratedSPDXFixtureParsesAndRequiresPlatformBinding(t *testing.T) {
	raw := fixture(t, "workflow-backend-spdx-predicate.json")
	parsed, err := parseSPDX(raw)
	if err != nil {
		t.Fatalf("actual workflow SPDX evidence did not parse: %v", err)
	}
	if parsed.PackageCount != 14 || parsed.Version != "2.3" {
		t.Fatalf("unexpected actual SBOM result: %#v", parsed)
	}
	if parsed.Platform != "" {
		t.Fatalf("published fixture unexpectedly claims platform %q", parsed.Platform)
	}
	// The current signed evidence is digest-bound but contains no platform
	// marker, so neither index platform can be independently associated with it.
	if parsed.Platform != "" {
		t.Fatal("missing platform marker matched an image platform")
	}
}

func TestSPDXMalformedEvidenceFailsClosed(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{`), json.RawMessage(`{"spdxVersion":"SPDX-2.3"}`)} {
		if _, err := parseSPDX(raw); err == nil {
			t.Errorf("parseSPDX(%q) unexpectedly passed", raw)
		}
	}
}

func TestWorkflowGeneratedGrypeFixtureReadsMatchArray(t *testing.T) {
	parsed, err := parseVulnPredicate(fixture(t, "workflow-frontend-grype-predicate.json"))
	if err != nil {
		t.Fatalf("actual Grype predicate did not parse: %v", err)
	}
	if parsed.Summary.High != 42 || parsed.Summary.Medium != 2 || parsed.Summary.Critical != 0 {
		t.Fatalf("unexpected Grype counts: %#v", parsed.Summary)
	}
	if parsed.Platform != "" {
		t.Fatalf("published fixture unexpectedly claims platform %q", parsed.Platform)
	}
}

func TestCosignVulnTypeDropsPlatformButCustomPredicatePreservesIt(t *testing.T) {
	// This uses the actual workflow-shaped Grype fixture and the Cosign library
	// version Chaincheck depends on. It reproduces why --type vuln lost the
	// platform field in the signed payload and guards the custom predicate fix.
	var predicate map[string]any
	if err := json.Unmarshal(fixture(t, "workflow-frontend-grype-predicate.json"), &predicate); err != nil {
		t.Fatal(err)
	}
	predicate["platform"] = map[string]any{"os": "linux", "architecture": "amd64"}
	predicateJSON, err := json.Marshal(predicate)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name         string
		cosignType   string
		wantType     string
		wantPlatform bool
	}{
		{name: "Cosign built-in vulnerability type drops extension", cosignType: "vuln", wantType: "https://cosign.sigstore.dev/attestation/vuln/v1", wantPlatform: false},
		{name: "custom platform-aware type preserves extension", cosignType: vulnPredicateType, wantType: vulnPredicateType, wantPlatform: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := cosignattestation.GenerateStatement(cosignattestation.GenerateOpts{
				Predicate: bytes.NewReader(predicateJSON),
				Type:      tc.cosignType,
				Digest:    strings.TrimPrefix("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "sha256:"),
				Repo:      "ghcr.io/tripleaze/chainguard-dashboard-frontend",
			})
			if err != nil {
				t.Fatalf("generate Cosign statement: %v", err)
			}
			encoded, err := json.Marshal(statement)
			if err != nil {
				t.Fatalf("marshal Cosign statement: %v", err)
			}
			var got struct {
				PredicateType string         `json:"predicateType"`
				Predicate     map[string]any `json:"predicate"`
			}
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatalf("decode generated Cosign statement: %v", err)
			}
			if got.PredicateType != tc.wantType {
				t.Fatalf("predicate type = %q, want %q", got.PredicateType, tc.wantType)
			}
			_, hasPlatform := got.Predicate["platform"]
			if hasPlatform != tc.wantPlatform {
				t.Fatalf("platform present = %t, want %t", hasPlatform, tc.wantPlatform)
			}
		})
	}
}

func TestGrypeMalformedAndMissingEvidenceFailClosed(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{`), json.RawMessage(`{"scanner":{"result":{"vulnerabilities":[]}}}`)} {
		if _, err := parseVulnPredicate(raw); err == nil {
			t.Errorf("parseVulnPredicate(%q) unexpectedly passed", raw)
		}
	}
}

func TestPlatformMarkerAllowsAMD64AndARM64(t *testing.T) {
	data, err := os.ReadFile("testdata/workflow-backend-spdx-predicate.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux/amd64", "linux/arm64"} {
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		doc["annotations"] = []any{map[string]any{"annotationType": "OTHER", "annotator": "Tool: Chaincheck", "annotationDate": "2026-12-09T00:00:00Z", "comment": "chaincheck.platform=" + platform}}
		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseSPDX(encoded)
		if err != nil {
			t.Fatalf("parse %s annotation: %v", platform, err)
		}
		if parsed.Platform != platform {
			t.Fatalf("got platform %q, want %q", parsed.Platform, platform)
		}
	}
}

func TestPlatformMarkersRejectUnknownAndDuplicate(t *testing.T) {
	data, err := os.ReadFile("testdata/workflow-backend-spdx-predicate.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, annotations := range [][]any{
		{map[string]any{"annotationType": "OTHER", "annotator": "Tool: Chaincheck", "annotationDate": "2026-12-09T00:00:00Z", "comment": "chaincheck.platform=linux/386"}},
		{map[string]any{"annotationType": "OTHER", "annotator": "Tool: Chaincheck", "annotationDate": "2026-12-09T00:00:00Z", "comment": "chaincheck.platform=linux/amd64"}, map[string]any{"annotationType": "OTHER", "annotator": "Tool: Chaincheck", "annotationDate": "2026-12-09T00:00:00Z", "comment": "chaincheck.platform=linux/arm64"}},
	} {
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		doc["annotations"] = annotations
		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseSPDX(encoded); err == nil {
			t.Fatal("invalid or ambiguous platform marker passed")
		}
	}
}

func TestVulnPlatformEvidenceSupportsBothArchitectures(t *testing.T) {
	data, err := os.ReadFile("testdata/workflow-frontend-grype-predicate.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		var pred map[string]any
		if err := json.Unmarshal(data, &pred); err != nil {
			t.Fatal(err)
		}
		pred["platform"] = map[string]any{"os": "linux", "architecture": arch}
		encoded, err := json.Marshal(pred)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseVulnPredicate(encoded)
		if err != nil {
			t.Fatalf("parse %s Grype predicate: %v", arch, err)
		}
		if parsed.Platform != "linux/"+arch {
			t.Fatalf("got platform %q", parsed.Platform)
		}
	}
}

func TestChildManifestEvidenceRelationship(t *testing.T) {
	const amd64Digest = "sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const arm64Digest = "sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	children := []registry.PlatformDigest{
		{OS: "linux", Architecture: "amd64", Platform: "linux/amd64", Digest: amd64Digest},
		{OS: "linux", Architecture: "arm64", Platform: "linux/arm64", Digest: arm64Digest},
	}
	for _, tc := range []struct {
		name, predicate string
		addPlatform     func(*testing.T, string) json.RawMessage
		platformParser  func(json.RawMessage) (string, error)
	}{
		{name: "SPDX", predicate: spdxPredicateType, addPlatform: spdxWithPlatform, platformParser: sbomPlatform},
		{name: "Grype", predicate: vulnPredicateType, addPlatform: vulnWithPlatform, platformParser: vulnPlatform},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valid := map[string][]AttestationStatement{
				amd64Digest: {childStatement(tc.predicate, amd64Digest, "linux/amd64", tc.addPlatform(t, "linux/amd64"))},
				arm64Digest: {childStatement(tc.predicate, arm64Digest, "linux/arm64", tc.addPlatform(t, "linux/arm64"))},
			}
			got, err := associatePlatformEvidence(children, valid, tc.predicate, tc.platformParser)
			if err != nil {
				t.Fatalf("matching child evidence rejected: %v", err)
			}
			if got["linux/amd64"].Child.Digest != amd64Digest || got["linux/arm64"].Child.Digest != arm64Digest {
				t.Fatalf("child mapping mismatch: %#v", got)
			}

			for _, wrong := range []struct{ arch, digest, marker string }{{"amd64 evidence on ARM64 child", arm64Digest, "linux/amd64"}, {"ARM64 evidence on AMD64 child", amd64Digest, "linux/arm64"}} {
				bad := map[string][]AttestationStatement{
					amd64Digest: {childStatement(tc.predicate, amd64Digest, "linux/amd64", tc.addPlatform(t, "linux/amd64"))},
					arm64Digest: {childStatement(tc.predicate, arm64Digest, "linux/arm64", tc.addPlatform(t, "linux/arm64"))},
				}
				bad[wrong.digest] = []AttestationStatement{childStatement(tc.predicate, wrong.digest, wrong.marker, tc.addPlatform(t, wrong.marker))}
				if _, err := associatePlatformEvidence(children, bad, tc.predicate, tc.platformParser); err == nil {
					t.Errorf("%s passed", wrong.arch)
				}
			}

			unrelated := "sha256:" + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
			badDigest := map[string][]AttestationStatement{
				amd64Digest: valid[amd64Digest], arm64Digest: valid[arm64Digest],
				unrelated: {childStatement(tc.predicate, unrelated, "linux/amd64", tc.addPlatform(t, "linux/amd64"))},
			}
			if _, err := associatePlatformEvidence(children, badDigest, tc.predicate, tc.platformParser); err == nil {
				t.Error("unrelated digest evidence passed")
			}
			if _, err := associatePlatformEvidence(children, map[string][]AttestationStatement{amd64Digest: valid[amd64Digest]}, tc.predicate, tc.platformParser); err == nil {
				t.Error("missing ARM64 child evidence passed")
			}
			duplicate := map[string][]AttestationStatement{amd64Digest: append(valid[amd64Digest], valid[amd64Digest][0]), arm64Digest: valid[arm64Digest]}
			if _, err := associatePlatformEvidence(children, duplicate, tc.predicate, tc.platformParser); err == nil {
				t.Error("duplicate child evidence passed")
			}
			wrongSubject := map[string][]AttestationStatement{amd64Digest: {childStatement(tc.predicate, unrelated, "linux/amd64", tc.addPlatform(t, "linux/amd64"))}, arm64Digest: valid[arm64Digest]}
			if _, err := associatePlatformEvidence(children, wrongSubject, tc.predicate, tc.platformParser); err == nil {
				t.Error("unrelated statement subject passed")
			}
			multipleSubjects := childStatement(tc.predicate, amd64Digest, "linux/amd64", tc.addPlatform(t, "linux/amd64"))
			multipleSubjects.Subject = append(multipleSubjects.Subject, AttestationSubject{Digest: map[string]string{"sha256": strings.TrimPrefix(unrelated, "sha256:")}})
			if _, err := associatePlatformEvidence(children, map[string][]AttestationStatement{amd64Digest: {multipleSubjects}, arm64Digest: valid[arm64Digest]}, tc.predicate, tc.platformParser); err == nil {
				t.Error("attestation with multiple image subjects passed")
			}
		})
	}
}

func TestDashboardIndexRequiresBothArchitectures(t *testing.T) {
	children := []registry.PlatformDigest{{OS: "linux", Architecture: "amd64", Platform: "linux/amd64", Digest: "sha256:" + strings.Repeat("a", 64)}}
	if err := requireDashboardPlatforms(children); err == nil {
		t.Fatal("AMD64-only index was accepted")
	}
	children = append(children, registry.PlatformDigest{OS: "linux", Architecture: "arm64", Platform: "linux/arm64", Digest: "sha256:" + strings.Repeat("b", 64)})
	if err := requireDashboardPlatforms(children); err != nil {
		t.Fatalf("complete dashboard platform set rejected: %v", err)
	}
	children = append(children, registry.PlatformDigest{OS: "linux", Architecture: "s390x", Platform: "linux/s390x", Digest: "sha256:" + strings.Repeat("c", 64)})
	if err := requireDashboardPlatforms(children); err == nil {
		t.Fatal("unexpected image platform was accepted")
	}
}

func childStatement(predicateType, subjectDigest, platform string, predicate json.RawMessage) AttestationStatement {
	return AttestationStatement{Type: "https://in-toto.io/Statement/v1", PredicateType: predicateType, Subject: []AttestationSubject{{Name: "test-image", Digest: map[string]string{"sha256": strings.TrimPrefix(subjectDigest, "sha256:")}}}, Predicate: predicate}
}

func spdxWithPlatform(t *testing.T, platform string) json.RawMessage {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(fixture(t, "workflow-backend-spdx-predicate.json"), &doc); err != nil {
		t.Fatal(err)
	}
	doc["annotations"] = []any{map[string]any{"annotationType": "OTHER", "annotator": "Tool: Chaincheck", "annotationDate": "2026-12-09T00:00:00Z", "comment": "chaincheck.platform=" + platform}}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func vulnWithPlatform(t *testing.T, platform string) json.RawMessage {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(fixture(t, "workflow-frontend-grype-predicate.json"), &doc); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(platform, "/")
	doc["platform"] = map[string]any{"os": parts[0], "architecture": parts[1]}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestActualGitHubSLSAProvenanceEvidence(t *testing.T) {
	var statement AttestationStatement
	if err := json.Unmarshal(fixture(t, "workflow-github-slsa-v1-statement.json"), &statement); err != nil {
		t.Fatal(err)
	}
	if statement.PredicateType != slsa1PredicateType || !statementSubjectMatches(statement.Subject, "4d3464ce0a58d7188ae99f16e5ac0823d7a787587437f468611433bf854e8215") {
		t.Fatal("fixture is not the expected digest-bound SLSA v1 statement")
	}
	cfg := config.Default()
	cfg.CertIdentity = "https://github.com/TripleAze/chainguard/.github/workflows/build-dashboard.yml@refs/heads/main"
	result, err := parseSLSAProvenance(statement, cfg)
	if err != nil {
		t.Fatalf("actual GitHub SLSA evidence did not parse: %v", err)
	}
	if result.BuilderID != cfg.CertIdentity || result.SourceRepo != "https://github.com/TripleAze/chainguard" || result.SourceRef != "main" || result.SourceCommit != "a088fe5" || result.SLSALevel != 3 {
		t.Fatalf("unexpected parsed SLSA result: %#v", result)
	}
}

func TestMalformedAndWrongIdentityProvenanceFailClosed(t *testing.T) {
	var statement AttestationStatement
	if err := json.Unmarshal(fixture(t, "workflow-github-slsa-v1-statement.json"), &statement); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.CertIdentity = "^wrong-workflow$"
	if _, err := parseSLSAProvenance(statement, cfg); err == nil {
		t.Fatal("wrong provenance builder identity passed")
	}
	statement.Predicate = json.RawMessage(`{"buildDefinition":{}}`)
	if _, err := parseSLSAProvenance(statement, config.Default()); err == nil {
		t.Fatal("incomplete SLSA evidence passed")
	}
}

func TestOCIReferrerDiscoversActualGitHubProvenance(t *testing.T) {
	if os.Getenv("CHAINCHECK_REGISTRY_INTEGRATION") != "1" {
		t.Skip("set CHAINCHECK_REGISTRY_INTEGRATION=1 to query public GHCR")
	}
	image := "ghcr.io/tripleaze/chainguard-dashboard-backend@sha256:4d3464ce0a58d7188ae99f16e5ac0823d7a787587437f468611433bf854e8215"
	cfg := config.Default()
	cfg.CertIdentity = "https://github.com/TripleAze/chainguard/.github/workflows/build-dashboard.yml@refs/heads/main"
	cfg.CertOIDCIssuer = "https://token.actions.githubusercontent.com"
	statements, err := verifyOCIReferrerAttestation(image, cfg)
	if err != nil {
		t.Fatalf("discover/verify OCI referrer provenance: %v", err)
	}
	foundProvenance := false
	for _, statement := range statements {
		if statement.PredicateType == slsa1PredicateType {
			if !statementSubjectMatches(statement.Subject, "4d3464ce0a58d7188ae99f16e5ac0823d7a787587437f468611433bf854e8215") {
				t.Fatal("referrer subject digest mismatch")
			}
			foundProvenance = true
			break
		}
	}
	if !foundProvenance {
		t.Fatal("OCI referrers did not include GitHub SLSA v1 provenance")
	}
	signature, err := VerifySignature(image, cfg)
	if err != nil || !signature.Passed {
		t.Fatalf("index-level signature did not verify: result=%#v err=%v", signature, err)
	}
	provenance, err := VerifyProvenance(image, cfg)
	if err != nil || !provenance.Passed {
		t.Fatalf("index-level provenance did not verify: result=%#v err=%v", provenance, err)
	}
}

func TestPublishedImagesFailClosedWithoutPlatformBoundEvidence(t *testing.T) {
	if os.Getenv("CHAINCHECK_REGISTRY_INTEGRATION") != "1" {
		t.Skip("set CHAINCHECK_REGISTRY_INTEGRATION=1 to query public GHCR")
	}
	cfg := config.Default()
	cfg.CertIdentity = "https://github.com/TripleAze/chainguard/.github/workflows/build-dashboard.yml@refs/heads/main"
	cfg.CertOIDCIssuer = "https://token.actions.githubusercontent.com"
	images := []string{
		"ghcr.io/tripleaze/chainguard-dashboard-backend@sha256:4d3464ce0a58d7188ae99f16e5ac0823d7a787587437f468611433bf854e8215",
		"ghcr.io/tripleaze/chainguard-dashboard-frontend@sha256:40518ecc86db4f3bad760d2d41a90edca1daab0a8bba2dbc91405900d9e61341",
	}
	for _, image := range images {
		t.Run(image, func(t *testing.T) {
			children, err := registry.PlatformDigests(image)
			if err != nil {
				t.Fatal(err)
			}
			if len(children) != 2 || children[0].Platform != "linux/amd64" || children[1].Platform != "linux/arm64" {
				t.Fatalf("unexpected published image index mapping: %#v", children)
			}
			for _, child := range children {
				t.Logf("GHCR index child: %s %s", child.Platform, child.Digest)
			}
			sbom, sbomErr := VerifySBOM(image, cfg)
			if sbom.Passed || sbomErr == nil {
				t.Fatalf("existing index-attached SBOM must fail child-manifest verification: %#v", sbom)
			}
			vuln, vulnErr := VerifyVuln(image, cfg)
			if vuln.Passed || vulnErr == nil {
				t.Fatalf("existing index-attached Grype evidence must fail child-manifest verification: %#v", vuln)
			}
		})
	}
}
