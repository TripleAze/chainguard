package verify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/TripleAze/chainguard/chaincheck/internal/config"
	registryclient "github.com/TripleAze/chainguard/chaincheck/internal/registry"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/sigstore/cosign/v2/pkg/cosign"
)

type DSSEEnvelope struct {
	Payload     string `json:"payload"`
	PayloadType string `json:"payloadType"`
}

type AttestationStatement struct {
	Type          string               `json:"_type"`
	Subject       []AttestationSubject `json:"subject"`
	PredicateType string               `json:"predicateType"`
	Predicate     json.RawMessage      `json:"predicate"`
}

type AttestationSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

func identitiesForConfig(cfg config.Config) []cosign.Identity {
	if cfg.CertIdentity != "" {
		return []cosign.Identity{{
			SubjectRegExp: cfg.CertIdentity,
			Issuer:        cfg.CertOIDCIssuer,
		}}
	}
	identities := make([]cosign.Identity, 0, len(cfg.Identities))
	for _, id := range cfg.Identities {
		identities = append(identities, cosign.Identity{SubjectRegExp: id.SubjectRegExp, Issuer: id.Issuer})
	}
	return identities
}

func verifyAttestation(imageRef string, cfg config.Config) ([]AttestationStatement, error) {
	return verifyAttestationFormat(imageRef, cfg, false)
}

func verifyOCIReferrerAttestation(imageRef string, cfg config.Config) ([]AttestationStatement, error) {
	return verifyAttestationFormat(imageRef, cfg, true)
}

func verifyAttestationFormat(imageRef string, cfg config.Config, bundleFormat bool) ([]AttestationStatement, error) {
	ref, err := name.ParseReference(imageRef)
	if err != nil {
		return nil, fmt.Errorf("parse image reference: %w", err)
	}
	if _, ok := ref.(name.Digest); !ok {
		resolved, err := registryclient.ResolveToDigest(imageRef)
		if err != nil {
			return nil, fmt.Errorf("resolve image digest: %w", err)
		}
		ref, err = name.ParseReference(resolved)
		if err != nil {
			return nil, fmt.Errorf("parse resolved image reference: %w", err)
		}
	}

	trustedMaterial, err := cosign.TrustedRoot()
	if err != nil {
		return nil, fmt.Errorf("load Sigstore trusted root: %w", err)
	}
	co := &cosign.CheckOpts{
		Identities:      identitiesForConfig(cfg),
		IgnoreTlog:      cfg.SkipTLog,
		TrustedMaterial: trustedMaterial,
		NewBundleFormat: bundleFormat,
	}

	verified, _, err := cosign.VerifyImageAttestations(context.Background(), ref, co)
	if err != nil {
		return nil, fmt.Errorf("verify image attestations: %w", err)
	}
	if len(verified) == 0 {
		return nil, errors.New("no verified attestations found")
	}

	expectedDigest, ok := ref.(name.Digest)
	if !ok {
		return nil, errors.New("attestation verification requires an immutable image digest")
	}

	var statements []AttestationStatement
	for i, att := range verified {
		rawPayload, err := att.Payload()
		if err != nil {
			return nil, fmt.Errorf("read verified attestation %d payload: %w", i, err)
		}

		var env DSSEEnvelope
		if err := json.Unmarshal(rawPayload, &env); err != nil {
			return nil, fmt.Errorf("decode verified attestation %d DSSE envelope: %w", i, err)
		}
		if env.PayloadType != "application/vnd.in-toto+json" || env.Payload == "" {
			return nil, fmt.Errorf("verified attestation %d has invalid DSSE payload type or empty payload", i)
		}

		innerPayload, err := base64.StdEncoding.DecodeString(env.Payload)
		if err != nil {
			return nil, fmt.Errorf("decode verified attestation %d payload: %w", i, err)
		}

		var stmt AttestationStatement
		if err := json.Unmarshal(innerPayload, &stmt); err != nil {
			return nil, fmt.Errorf("decode verified attestation %d in-toto statement: %w", i, err)
		}
		if stmt.Type != "https://in-toto.io/Statement/v1" && stmt.Type != "https://in-toto.io/Statement/v0.1" {
			return nil, fmt.Errorf("verified attestation %d has unsupported in-toto statement type %q", i, stmt.Type)
		}
		if stmt.PredicateType == "" || len(stmt.Predicate) == 0 || string(stmt.Predicate) == "null" {
			return nil, fmt.Errorf("verified attestation %d is missing predicate type or predicate", i)
		}
		if !statementSubjectMatches(stmt.Subject, expectedDigest.DigestStr()) {
			return nil, fmt.Errorf("verified attestation %d subject does not match image digest %s", i, expectedDigest.DigestStr())
		}

		statements = append(statements, stmt)
	}

	return statements, nil
}

func statementSubjectMatches(subjects []AttestationSubject, digest string) bool {
	for _, subject := range subjects {
		if strings.EqualFold(subject.Digest["sha256"], strings.TrimPrefix(digest, "sha256:")) {
			return true
		}
	}
	return false
}
