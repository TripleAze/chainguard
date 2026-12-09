package registry

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func ResolveDigest(imageRef string) (string, error) {
	ref, err := name.ParseReference(imageRef)
	if err != nil {
		return "", fmt.Errorf("invalid image reference: %w", err)
	}

	opts := []remote.Option{}
	if token := os.Getenv("CHAINCHECK_REGISTRY_TOKEN"); token != "" {
		opts = append(opts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: token})))
	}

	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return "", fmt.Errorf("failed to get image: %w", err)
	}

	return desc.Digest.String(), nil
}

func ParseImageRef(imageRef string) (repo string, digest string, err error) {
	ref, err := name.ParseReference(imageRef)
	if err != nil {
		return "", "", fmt.Errorf("invalid image reference: %w", err)
	}

	if digestRef, ok := ref.(name.Digest); ok {
		return digestRef.Context().Name(), digestRef.DigestStr(), nil
	}

	tagRef, ok := ref.(name.Tag)
	if !ok {
		return "", "", fmt.Errorf("unexpected reference type")
	}

	opts := []remote.Option{}
	if token := os.Getenv("CHAINCHECK_REGISTRY_TOKEN"); token != "" {
		opts = append(opts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: token})))
	}

	desc, err := remote.Get(tagRef, opts...)
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve tag to digest: %w", err)
	}

	return tagRef.Context().Name(), desc.Digest.String(), nil
}

func ResolveToDigest(imageRef string) (digestRef string, err error) {
	ref, err := name.ParseReference(imageRef)
	if err != nil {
		return "", fmt.Errorf("invalid image reference: %w", err)
	}

	if _, ok := ref.(name.Digest); ok {
		return imageRef, nil
	}

	tagRef, ok := ref.(name.Tag)
	if !ok {
		return "", fmt.Errorf("unexpected reference type")
	}

	opts := []remote.Option{}
	if token := os.Getenv("CHAINCHECK_REGISTRY_TOKEN"); token != "" {
		opts = append(opts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: token})))
	}

	desc, err := remote.Get(tagRef, opts...)
	if err != nil {
		return "", fmt.Errorf("failed to resolve tag to digest: %w", err)
	}

	return fmt.Sprintf("%s@%s", tagRef.Context().Name(), desc.Digest.String()), nil
}

// PlatformDigest identifies a child image manifest in an OCI image index.
type PlatformDigest struct {
	OS           string
	Architecture string
	Platform     string
	Digest       string
}

// PlatformDigests resolves an immutable image reference to its concrete image
// manifest digest(s). Index descriptors without a recognized platform (such as
// BuildKit's unknown/unknown attestation descriptor) are ignored. Duplicate
// platform descriptors and malformed child digests fail closed.
func PlatformDigests(imageRef string) ([]PlatformDigest, error) {
	ref, err := name.ParseReference(imageRef)
	if err != nil {
		return nil, fmt.Errorf("invalid image reference: %w", err)
	}
	desc, err := remote.Get(ref, registryOptions()...)
	if err != nil {
		return nil, fmt.Errorf("fetch image descriptor: %w", err)
	}
	if desc.MediaType.IsIndex() {
		index, err := desc.ImageIndex()
		if err != nil {
			return nil, fmt.Errorf("read image index: %w", err)
		}
		manifest, err := index.IndexManifest()
		if err != nil {
			return nil, fmt.Errorf("read image index manifest: %w", err)
		}
		children, err := platformDigestsFromDescriptors(manifest.Manifests)
		if err != nil {
			return nil, err
		}
		if err := validateChildConfigPlatforms(ref.Context().Name(), children); err != nil {
			return nil, err
		}
		return children, nil
	}
	image, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("read image manifest: %w", err)
	}
	config, err := image.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read image config platform: %w", err)
	}
	platform := platformKey(config.OS, config.Architecture)
	if platform == "" {
		return nil, fmt.Errorf("image digest %s has no OS/architecture metadata", ref)
	}
	return []PlatformDigest{{OS: config.OS, Architecture: config.Architecture, Platform: platform, Digest: desc.Digest.String()}}, nil
}

func validateChildConfigPlatforms(repository string, children []PlatformDigest) error {
	for _, child := range children {
		childRef, err := name.ParseReference(repository + "@" + child.Digest)
		if err != nil {
			return fmt.Errorf("parse %s child manifest reference: %w", child.Platform, err)
		}
		desc, err := remote.Get(childRef, registryOptions()...)
		if err != nil {
			return fmt.Errorf("fetch %s child manifest %s: %w", child.Platform, child.Digest, err)
		}
		image, err := desc.Image()
		if err != nil {
			return fmt.Errorf("read %s child manifest: %w", child.Platform, err)
		}
		config, err := image.ConfigFile()
		if err != nil {
			return fmt.Errorf("read %s child image config: %w", child.Platform, err)
		}
		actual := platformKey(config.OS, config.Architecture)
		if actual != child.Platform {
			return fmt.Errorf("index descriptor says %s for %s, child image config reports %s", child.Platform, child.Digest, actual)
		}
	}
	return nil
}

// Platforms preserves the earlier platform-only API for callers that only need
// the architecture list. Verification code should use PlatformDigests.
func Platforms(imageRef string) ([]string, error) {
	children, err := PlatformDigests(imageRef)
	if err != nil {
		return nil, err
	}
	platforms := make([]string, 0, len(children))
	for _, child := range children {
		platforms = append(platforms, child.Platform)
	}
	return platforms, nil
}

func platformDigestsFromDescriptors(descriptors []v1.Descriptor) ([]PlatformDigest, error) {
	seen := make(map[string]struct{})
	var platforms []PlatformDigest
	for _, descriptor := range descriptors {
		if descriptor.Platform == nil {
			continue
		}
		platform := platformKey(descriptor.Platform.OS, descriptor.Platform.Architecture)
		if platform == "" {
			continue
		}
		if _, ok := seen[platform]; ok {
			return nil, fmt.Errorf("image index contains multiple child manifests for platform %s", platform)
		}
		if !strings.HasPrefix(descriptor.Digest.String(), "sha256:") || len(strings.TrimPrefix(descriptor.Digest.String(), "sha256:")) != 64 {
			return nil, fmt.Errorf("image index has malformed child digest for platform %s", platform)
		}
		seen[platform] = struct{}{}
		platforms = append(platforms, PlatformDigest{OS: descriptor.Platform.OS, Architecture: descriptor.Platform.Architecture, Platform: platform, Digest: descriptor.Digest.String()})
	}
	sort.Slice(platforms, func(i, j int) bool { return platforms[i].Platform < platforms[j].Platform })
	return platforms, nil
}

func platformKey(osName, architecture string) string {
	osName = strings.ToLower(strings.TrimSpace(osName))
	architecture = strings.ToLower(strings.TrimSpace(architecture))
	if osName == "" || architecture == "" || osName == "unknown" || architecture == "unknown" {
		return ""
	}
	return osName + "/" + architecture
}

func registryOptions() []remote.Option {
	if token := os.Getenv("CHAINCHECK_REGISTRY_TOKEN"); token != "" {
		return []remote.Option{remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: token}))}
	}
	return nil
}
