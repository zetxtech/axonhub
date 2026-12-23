// Package media serves stable, publicly reachable links to objects stored in a
// DataStorage backend. A link is an HMAC-signed token carrying the storage id and
// the object key; the request is answered with a 302 to the backend's own object
// URL. The public link therefore never changes when the backend endpoint, bucket
// or credentials change.
package media

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/objects"
)

// Path is the public prefix of a media link. It is intentionally outside /admin
// so browsers holding only a link can use it.
const Path = "/media/"

// RoutePath is the gin route pattern for a media link.
const RoutePath = Path + ":token"

// tokenDomain separates media token signatures from other HMAC uses of the
// system secret.
const tokenDomain = "media|"

type tokenPayload struct {
	StorageID int    `json:"d"`
	Key       string `json:"k"`
}

// SignToken returns the path segment that identifies one stored object. The
// signature covers the exact storage id and key, so a token cannot be edited to
// point at another object.
func SignToken(secret string, storageID int, key string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("media token secret is empty")
	}
	if storageID <= 0 {
		return "", errors.New("media token storage id must be positive")
	}
	if strings.TrimSpace(key) == "" {
		return "", errors.New("media token key is empty")
	}
	payload, err := json.Marshal(tokenPayload{StorageID: storageID, Key: key})
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + signToken(secret, encoded), nil
}

func signToken(secret, encoded string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tokenDomain + encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ParseToken validates a media token and returns the storage id and object key.
func ParseToken(secret, token string) (int, string, error) {
	if strings.TrimSpace(secret) == "" {
		return 0, "", errors.New("media token secret is empty")
	}
	encoded, signature, ok := strings.Cut(token, ".")
	if !ok || encoded == "" || signature == "" {
		return 0, "", errors.New("malformed media token")
	}
	expected := signToken(secret, encoded)
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return 0, "", errors.New("invalid media token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return 0, "", errors.New("malformed media token payload")
	}
	var payload tokenPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0, "", errors.New("malformed media token payload")
	}
	if payload.StorageID <= 0 || strings.TrimSpace(payload.Key) == "" {
		return 0, "", errors.New("incomplete media token payload")
	}
	return payload.StorageID, payload.Key, nil
}

// Link returns the public path for one stored object.
func Link(secret string, storageID int, key string) (string, error) {
	token, err := SignToken(secret, storageID, key)
	if err != nil {
		return "", err
	}
	return Path + token, nil
}

// ObjectURL builds the backend object URL a media link redirects to. It reports
// false when the storage type has no directly addressable object URL (database,
// fs, webdav).
func ObjectURL(ds *ent.DataStorage, key string) (string, bool) {
	if ds == nil || ds.Settings == nil || strings.TrimSpace(key) == "" {
		return "", false
	}
	switch ds.Type {
	case datastorage.TypeS3:
		return s3ObjectURL(ds.Settings.S3, key)
	default:
		return "", false
	}
}

func s3ObjectURL(cfg *objects.S3, key string) (string, bool) {
	if cfg == nil || strings.TrimSpace(cfg.BucketName) == "" || strings.TrimSpace(cfg.Endpoint) == "" {
		return "", false
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "https://" + base
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" {
		return "", false
	}
	objectKey := escapeObjectKey(key)
	if cfg.PathStyle {
		return parsed.Scheme + "://" + parsed.Host + "/" + cfg.BucketName + "/" + objectKey, true
	}
	return parsed.Scheme + "://" + cfg.BucketName + "." + parsed.Host + "/" + objectKey, true
}

// escapeObjectKey keeps path separators but escapes every other segment so a
// crafted key cannot change the object path.
func escapeObjectKey(key string) string {
	trimmed := strings.Trim(key, "/")
	if trimmed == "" {
		return ""
	}
	segments := strings.Split(trimmed, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

// URLSigner mints a time-limited read URL for one stored object. A storage
// service that cannot presign returns an error, and the request falls back to
// the plain object URL.
type URLSigner interface {
	PresignGetURL(ctx context.Context, ds *ent.DataStorage, key string, ttl time.Duration) (string, error)
}

// PresignTTL is how long a redirect target stays valid. The public media link
// itself never expires: every request re-signs.
const PresignTTL = time.Hour

// TargetURL resolves the redirect target for a stored object: a presigned URL
// when the storage supports it, otherwise the plain object URL. Private buckets
// therefore work without a bucket policy change.
func TargetURL(ctx context.Context, signer URLSigner, ds *ent.DataStorage, key string) (string, bool) {
	if signer != nil {
		if signed, err := signer.PresignGetURL(ctx, ds, key, PresignTTL); err == nil && signed != "" {
			return signed, true
		}
	}
	return ObjectURL(ds, key)
}

// Redirect answers a media request by redirecting to the resolved object URL.
func Redirect(c *gin.Context, target string) {
	if target == "" {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=300")
	c.Redirect(http.StatusFound, target)
}

// ErrorMessage is a stable, non-sensitive description for logs.
func ErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("media: %s", err.Error())
}
