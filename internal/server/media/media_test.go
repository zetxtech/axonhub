package media

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/objects"
)

func TestTokenRoundTrip(t *testing.T) {
	const secret = "test-secret"
	token, err := SignToken(secret, 7, "/plugin-images/1/2026-12/abc.png")
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	storageID, key, err := ParseToken(secret, token)
	if err != nil {
		t.Fatalf("ParseToken: %v", err)
	}
	if storageID != 7 || key != "/plugin-images/1/2026-12/abc.png" {
		t.Fatalf("unexpected payload: %d %q", storageID, key)
	}
}

func TestTokenRejectsTampering(t *testing.T) {
	const secret = "test-secret"
	token, err := SignToken(secret, 7, "/a.png")
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}

	if _, _, err := ParseToken("other-secret", token); err == nil {
		t.Fatal("expected signature mismatch with a different secret")
	}

	encoded, signature, _ := strings.Cut(token, ".")
	flipped := "A" + encoded[1:]
	if _, _, err := ParseToken(secret, flipped+"."+signature); err == nil {
		t.Fatal("expected a rejected payload after editing it")
	}
	if _, _, err := ParseToken(secret, encoded); err == nil {
		t.Fatal("expected a malformed token to be rejected")
	}
}

func s3Storage(pathStyle bool) *ent.DataStorage {
	return &ent.DataStorage{
		ID:   3,
		Type: datastorage.TypeS3,
		Settings: &objects.DataStorageSettings{
			S3: &objects.S3{
				BucketName: "axonhub-media",
				Endpoint:   "https://oss-cn-hangzhou.aliyuncs.com",
				Region:     "cn-hangzhou",
				PathStyle:  pathStyle,
			},
		},
	}
}

func TestObjectURLVirtualHosted(t *testing.T) {
	got, ok := ObjectURL(s3Storage(false), "/plugin-images/1/a.png")
	if !ok {
		t.Fatal("expected an object URL")
	}
	want := "https://axonhub-media.oss-cn-hangzhou.aliyuncs.com/plugin-images/1/a.png"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestObjectURLPathStyle(t *testing.T) {
	got, ok := ObjectURL(s3Storage(true), "/plugin-images/1/a.png")
	if !ok {
		t.Fatal("expected an object URL")
	}
	want := "https://oss-cn-hangzhou.aliyuncs.com/axonhub-media/plugin-images/1/a.png"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestObjectURLRejectsUnsupportedStorage(t *testing.T) {
	dir := "/tmp/media"
	ds := &ent.DataStorage{ID: 1, Type: datastorage.TypeFs, Settings: &objects.DataStorageSettings{Directory: &dir}}
	if _, ok := ObjectURL(ds, "/a.png"); ok {
		t.Fatal("fs storage must not resolve to a redirect URL")
	}
}

func TestObjectURLEscapesSegments(t *testing.T) {
	got, ok := ObjectURL(s3Storage(true), "/a b/c?d.png")
	if !ok {
		t.Fatal("expected an object URL")
	}
	if strings.Contains(got, " ") || strings.Contains(got, "?") {
		t.Fatalf("key was not escaped: %q", got)
	}
	if !strings.HasSuffix(got, "/a%20b/c%3Fd.png") {
		t.Fatalf("unexpected escaped key: %q", got)
	}
}

type fakeSigner struct {
	url string
	err error
}

func (f fakeSigner) PresignGetURL(context.Context, *ent.DataStorage, string, time.Duration) (string, error) {
	return f.url, f.err
}

func TestTargetURLUsesPresignedURL(t *testing.T) {
	ds := s3Storage(false)
	signed := "https://s3.example/axonhub/a.png?X-Amz-Signature=abc"
	got, ok := TargetURL(context.Background(), fakeSigner{url: signed}, ds, "/a.png")
	if !ok || got != signed {
		t.Fatalf("got %q ok=%v, want the presigned URL", got, ok)
	}
}

func TestTargetURLFallsBackToObjectURL(t *testing.T) {
	ds := s3Storage(true)
	got, ok := TargetURL(context.Background(), fakeSigner{err: errors.New("unsupported")}, ds, "/a.png")
	if !ok {
		t.Fatal("expected a fallback object URL")
	}
	want := "https://oss-cn-hangzhou.aliyuncs.com/axonhub-media/a.png"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestTargetURLWithoutSigner(t *testing.T) {
	ds := s3Storage(true)
	got, ok := TargetURL(context.Background(), nil, ds, "/a.png")
	if !ok || got != "https://oss-cn-hangzhou.aliyuncs.com/axonhub-media/a.png" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}
