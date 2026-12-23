package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/media"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/plugin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// maxGeneratedImageBytes bounds one host-side image. It matches the gateway's
// download bound for provider-hosted image URLs.
const maxGeneratedImageBytes = 64 << 20

// PluginImageGenerator runs a plugin-requested image generation through the
// gateway's normal image routing and stores the result under the configured
// DataStorage. It implements plugin.ImageGenerator; the plugin runtime never
// links this layer.
type PluginImageGenerator struct {
	orchestrator *orchestrator.ChatCompletionOrchestrator
	storages     *biz.DataStorageService
	system       *biz.SystemService
	publicURL    string
}

// NewPluginImageGenerator builds the generator from the already-configured image
// handlers plus the storage, system and public-URL services.
func NewPluginImageGenerator(
	handlers *OpenAIHandlers,
	storages *biz.DataStorageService,
	system *biz.SystemService,
	publicURL string,
) *PluginImageGenerator {
	generator := &PluginImageGenerator{
		storages:  storages,
		system:    system,
		publicURL: strings.TrimRight(strings.TrimSpace(publicURL), "/"),
	}
	if handlers != nil && handlers.ImageGenerationHandlers != nil {
		generator.orchestrator = handlers.ImageGenerationHandlers.ChatCompletionOrchestrator
	}
	return generator
}

// GenerateImages implements plugin.ImageGenerator.
func (g *PluginImageGenerator) GenerateImages(ctx context.Context, req plugin.ImageGenerateRequest) ([]plugin.GeneratedImage, error) {
	if g == nil || g.orchestrator == nil {
		return nil, errors.New("image generation is unavailable")
	}
	if g.storages == nil || g.system == nil {
		return nil, errors.New("image storage is unavailable")
	}
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("model and prompt are required")
	}

	body := map[string]any{"model": req.Model, "prompt": req.Prompt, "n": 1}
	if req.Size != "" {
		body["size"] = req.Size
	}
	if req.Quality != "" {
		body["quality"] = req.Quality
	}
	if req.OutputFormat != "" {
		body["output_format"] = req.OutputFormat
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode image request: %w", err)
	}

	httpReq := &httpclient.Request{
		Method:      http.MethodPost,
		Path:        "/v1/images/generations",
		Headers:     http.Header{"Content-Type": []string{"application/json"}},
		Body:        payload,
		RequestType: llm.RequestTypeImage.String(),
		APIFormat:   llm.APIFormatOpenAIImageGeneration.String(),
	}

	result, err := g.orchestrator.Process(ctx, httpReq)
	if err != nil {
		return nil, fmt.Errorf("image generation failed: %w", err)
	}
	if result.ChatCompletion == nil {
		return nil, errors.New("image generation returned no response")
	}

	var parsed llm.ImageResponse
	if err := json.Unmarshal(result.ChatCompletion.Body, &parsed); err != nil {
		return nil, fmt.Errorf("unexpected image response: %w", err)
	}
	if len(parsed.Data) == 0 {
		return nil, errors.New("image generation produced no image")
	}

	ds, err := g.resolveStorage(ctx, req.StorageID)
	if err != nil {
		return nil, err
	}

	secret, err := authz.RunWithSystemBypass(ctx, "plugin-image-secret", func(bypass context.Context) (string, error) {
		return g.system.SecretKey(bypass)
	})
	if err != nil {
		return nil, fmt.Errorf("media secret is unavailable: %w", err)
	}

	projectID, _ := contexts.GetProjectID(ctx)
	out := make([]plugin.GeneratedImage, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		data, contentType, err := g.imageBytes(ctx, item)
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			continue
		}
		key := buildImageStorageKey(projectID, extensionForContentType(contentType))
		if err := g.storages.SaveData(ctx, ds, key, data); err != nil {
			return nil, fmt.Errorf("save generated image: %w", err)
		}
		path, err := media.Link(secret, ds.ID, key)
		if err != nil {
			return nil, err
		}
		image := plugin.GeneratedImage{
			Path:        path,
			ContentType: contentType,
			Bytes:       int64(len(data)),
		}
		if g.publicURL != "" {
			image.URL = g.publicURL + path
		}
		out = append(out, image)
	}
	if len(out) == 0 {
		return nil, errors.New("image generation produced no image data")
	}
	return out, nil
}

// resolveStorage returns the DataStorage to write into. An explicit id wins;
// zero uses the system default. Database storage cannot hold object bytes, so it
// is rejected for both paths.
func (g *PluginImageGenerator) resolveStorage(ctx context.Context, storageID int) (*ent.DataStorage, error) {
	var ds *ent.DataStorage
	if storageID > 0 {
		resolved, err := g.storages.GetDataStorageByID(ctx, storageID)
		if err != nil {
			return nil, fmt.Errorf("data storage %d is not available: %w", storageID, err)
		}
		ds = resolved
	} else {
		resolved, err := g.storages.GetDefaultDataStorage(ctx)
		if err != nil {
			return nil, fmt.Errorf("no data storage configured: %w", err)
		}
		ds = resolved
	}
	if ds.Type == datastorage.TypeDatabase {
		return nil, fmt.Errorf("data storage %d is a database storage; image storage requires a file-based storage (s3, fs, gcs or webdav)", ds.ID)
	}
	return ds, nil
}

// imageBytes materializes one image as bytes. Providers that return b64_json are
// used directly; URL results are downloaded under SSRF protection.
func (g *PluginImageGenerator) imageBytes(ctx context.Context, item llm.ImageData) ([]byte, string, error) {
	if encoded := strings.TrimSpace(item.B64JSON); encoded != "" {
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, "", fmt.Errorf("decode generated image: %w", err)
		}
		return data, http.DetectContentType(data), nil
	}
	rawURL := strings.TrimSpace(item.URL)
	if rawURL == "" {
		return nil, "", errors.New("generated image has neither b64_json nor url")
	}
	data, err := g.downloadImage(ctx, rawURL)
	if err != nil {
		return nil, "", err
	}
	return data, http.DetectContentType(data), nil
}

func (g *PluginImageGenerator) downloadImage(ctx context.Context, rawURL string) ([]byte, error) {
	if _, err := httpclient.ValidatePublicURL(ctx, rawURL); err != nil {
		return nil, fmt.Errorf("unsafe generated image URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create image download request: %w", err)
	}
	client := httpclient.NewSSRFSafeClient()
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download generated image: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download generated image: HTTP %d", resp.StatusCode)
	}
	data, err := httpclient.ReadAllLimited(resp.Body, maxGeneratedImageBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read generated image: %w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("downloaded generated image is empty")
	}
	return data, nil
}

// buildImageStorageKey names one stored image. The project id keeps objects
// attributable; the random part avoids collisions across concurrent requests.
// The key is relative (no leading slash) so file-based storages resolve it
// under their configured root.
func buildImageStorageKey(projectID int, ext string) string {
	return fmt.Sprintf("plugin-images/%d/%s/%s.%s", projectID, time.Now().UTC().Format("2006/01"), randomKeyPart(), ext)
}

func randomKeyPart() string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

func extensionForContentType(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])) {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return "bin"
	}
}
