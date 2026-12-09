package verify

import (
	"encoding/json"
	"fmt"

	"github.com/TripleAze/chainguard/chaincheck/internal/config"
	"github.com/TripleAze/chainguard/chaincheck/internal/registry"
	"github.com/google/go-containerregistry/pkg/name"
)

type verifiedPlatformStatement struct {
	Child     registry.PlatformDigest
	Statement AttestationStatement
}

// verifiedPlatformAttestations discovers attestations on each child manifest,
// verifies signer and subject using Cosign, then maps signed platform metadata
// back to the matching descriptor in the inspected index.
func verifiedPlatformAttestations(indexRef string, cfg config.Config, predicateType string, parsePlatform func(json.RawMessage) (string, error)) (map[string]verifiedPlatformStatement, []registry.PlatformDigest, error) {
	children, err := registry.PlatformDigests(indexRef)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve index child manifests: %w", err)
	}
	if len(children) == 0 {
		return nil, nil, fmt.Errorf("image index contains no platform manifests")
	}
	if err := requireDashboardPlatforms(children); err != nil {
		return nil, nil, err
	}
	immutableRef, err := registry.ResolveToDigest(indexRef)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve immutable index reference: %w", err)
	}
	parsedRef, err := name.ParseReference(immutableRef)
	if err != nil {
		return nil, nil, fmt.Errorf("parse immutable index reference: %w", err)
	}
	repository := parsedRef.Context().Name()

	statementsByDigest := make(map[string][]AttestationStatement, len(children))
	for _, child := range children {
		childRef := repository + "@" + child.Digest
		statements, err := verifyAttestation(childRef, cfg)
		if err != nil {
			return nil, nil, fmt.Errorf("verify attestations for %s child %s: %w", child.Platform, child.Digest, err)
		}
		statementsByDigest[child.Digest] = statements
	}
	byPlatform, err := associatePlatformEvidence(children, statementsByDigest, predicateType, parsePlatform)
	if err != nil {
		return nil, nil, err
	}
	return byPlatform, children, nil
}

func requireDashboardPlatforms(children []registry.PlatformDigest) error {
	present := make(map[string]struct{}, len(children))
	for _, child := range children {
		if child.OS != "linux" || (child.Architecture != "amd64" && child.Architecture != "arm64") {
			return fmt.Errorf("unexpected image platform %s", child.Platform)
		}
		present[child.Platform] = struct{}{}
	}
	for _, required := range []string{"linux/amd64", "linux/arm64"} {
		if _, ok := present[required]; !ok {
			return fmt.Errorf("image index is missing required platform %s", required)
		}
	}
	return nil
}

// associatePlatformEvidence validates the child-digest / subject / platform
// relationship after Cosign signature verification. This pure step is covered
// with positive and negative mapping tests.
func associatePlatformEvidence(children []registry.PlatformDigest, statementsByDigest map[string][]AttestationStatement, predicateType string, parsePlatform func(json.RawMessage) (string, error)) (map[string]verifiedPlatformStatement, error) {
	childByDigest := make(map[string]registry.PlatformDigest, len(children))
	for _, child := range children {
		if _, duplicate := childByDigest[child.Digest]; duplicate {
			return nil, fmt.Errorf("duplicate image child digest %s", child.Digest)
		}
		childByDigest[child.Digest] = child
	}
	for digest, statements := range statementsByDigest {
		if _, isChild := childByDigest[digest]; isChild {
			continue
		}
		for _, statement := range statements {
			if statement.PredicateType == predicateType {
				return nil, fmt.Errorf("evidence references digest %s which is not a child of the inspected index", digest)
			}
		}
	}

	byPlatform := make(map[string]verifiedPlatformStatement, len(children))
	for _, child := range children {
		count := 0
		for _, statement := range statementsByDigest[child.Digest] {
			if statement.PredicateType != predicateType {
				continue
			}
			count++
			if !statementHasOnlySubjectDigest(statement.Subject, child.Digest) {
				return nil, fmt.Errorf("attestation subject does not match %s child digest %s", child.Platform, child.Digest)
			}
			platform, err := parsePlatform(statement.Predicate)
			if err != nil {
				return nil, fmt.Errorf("malformed %s evidence for %s child: %w", predicateType, child.Platform, err)
			}
			if platform != child.Platform {
				return nil, fmt.Errorf("%s evidence platform %s does not match child manifest platform %s", predicateType, platform, child.Platform)
			}
			if _, duplicate := byPlatform[platform]; duplicate {
				return nil, fmt.Errorf("duplicate %s evidence for %s", predicateType, platform)
			}
			byPlatform[platform] = verifiedPlatformStatement{Child: child, Statement: statement}
		}
		if count == 0 {
			return nil, fmt.Errorf("missing %s evidence for %s child manifest %s", predicateType, child.Platform, child.Digest)
		}
		if count != 1 {
			return nil, fmt.Errorf("expected exactly one %s attestation for %s child; found %d", predicateType, child.Platform, count)
		}
	}
	if len(byPlatform) != len(children) {
		return nil, fmt.Errorf("platform evidence coverage does not match image index")
	}
	return byPlatform, nil
}

func statementHasOnlySubjectDigest(subjects []AttestationSubject, digest string) bool {
	return len(subjects) == 1 && statementSubjectMatches(subjects, digest)
}

func sbomPlatform(raw json.RawMessage) (string, error) {
	parsed, err := parseSPDX(raw)
	return parsed.Platform, err
}

func vulnPlatform(raw json.RawMessage) (string, error) {
	parsed, err := parseVulnPredicate(raw)
	return parsed.Platform, err
}
