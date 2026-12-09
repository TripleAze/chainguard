package registry

import (
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestPlatformDigestsExtractChildrenAndIgnoreBuildAttestations(t *testing.T) {
	descriptors := []v1.Descriptor{
		{Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
		{Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("b", 64)}, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
		{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}},
		{},
	}
	got, err := platformDigestsFromDescriptors(descriptors)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d child manifests, want two", len(got))
	}
	if got[0].Platform != "linux/amd64" || got[0].Digest != "sha256:"+strings.Repeat("a", 64) {
		t.Fatalf("unexpected AMD64 child: %#v", got[0])
	}
	if got[1].Platform != "linux/arm64" || got[1].Digest != "sha256:"+strings.Repeat("b", 64) {
		t.Fatalf("unexpected ARM64 child: %#v", got[1])
	}
}

func TestPlatformDigestsRejectDuplicateOrMalformedChildren(t *testing.T) {
	amd64 := v1.Descriptor{Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}
	for _, descriptors := range [][]v1.Descriptor{
		{amd64, amd64},
		{{Digest: v1.Hash{Algorithm: "sha256", Hex: "bad"}, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
	} {
		if _, err := platformDigestsFromDescriptors(descriptors); err == nil {
			t.Fatal("invalid platform digest mapping passed")
		}
	}
}
