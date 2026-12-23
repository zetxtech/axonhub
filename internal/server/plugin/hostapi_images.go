package plugin

import (
	"context"
	"math"
	"strings"

	"github.com/MoeForge/moejs"
	"github.com/MoeForge/moejs/engine"
)

// permImages gates ctx.axonhub.images. It is a plugin-only permission: the host
// runs a real image generation on the plugin's behalf and stores the result.
const permImages = "images"

// ImageGenerateRequest is one host-side image generation. Only the fields the
// OpenAI-compatible Images API accepts are carried; the host applies the normal
// channel routing, quota accounting and billing. StorageID selects the
// DataStorage to write into; zero uses the system default storage.
//
// Image optionally names a source image. When it is set the host runs an image
// edit (POST /v1/images/edits) on that image instead of a plain generation; the
// source may be one of the host's own media links or a data URL.
type ImageGenerateRequest struct {
	Model        string
	Prompt       string
	Size         string
	Quality      string
	OutputFormat string
	Image        string
	StorageID    int
}

// GeneratedImage is one stored image reachable through a stable media path. URL
// is the absolute link when the host knows its public base URL, otherwise empty
// and Path (a root-relative media link) is used instead.
type GeneratedImage struct {
	Path        string `json:"path"`
	URL         string `json:"url"`
	ContentType string `json:"contentType"`
	Bytes       int64  `json:"bytes"`
}

// ImageGenerator runs one image generation through the gateway's normal routing
// and persists the result. The implementation lives outside this package, so the
// plugin runtime never links the API layer.
type ImageGenerator interface {
	GenerateImages(ctx context.Context, req ImageGenerateRequest) ([]GeneratedImage, error)
}

type imageGenerationKey struct{}

// WithImageGenerationInProgress marks the context of a nested host-side image
// generation so a hook running inside it cannot start another one.
func WithImageGenerationInProgress(ctx context.Context) context.Context {
	return context.WithValue(ctx, imageGenerationKey{}, true)
}

// SetImageGenerator installs the host-side image generator. The server wiring
// calls it once during startup, before any plugin hook runs.
func (m *Manager) SetImageGenerator(generator ImageGenerator) {
	if m == nil {
		return
	}
	m.imagesMu.Lock()
	m.images = generator
	m.imagesMu.Unlock()
}

func (m *Manager) imageGenerator() ImageGenerator {
	if m == nil {
		return nil
	}
	m.imagesMu.RLock()
	defer m.imagesMu.RUnlock()
	return m.images
}

// ImageGenerationInProgress reports whether ctx already belongs to a host-side
// image generation.
func ImageGenerationInProgress(ctx context.Context) bool {
	active, _ := ctx.Value(imageGenerationKey{}).(bool)
	return active
}

// attachImagesAPI exposes ctx.axonhub.images for the request and response hooks.
// onEvent keeps its own axonhub object, so the two never collide.
func (h *hostCall) attachImagesAPI(ctxObj *moejs.Object) error {
	switch h.export {
	case onRequestExport, onResponseExport, onStreamChunkExport:
	default:
		return nil
	}
	realm := h.rt.Realm()
	images := realm.NewObject()
	if err := defineHostFn(h.rt, images, "generate", 1, h.imagesGenerate); err != nil {
		return err
	}
	axonhub := realm.NewObject()
	if err := defineValue(h.rt, axonhub, "images", engine.ObjectValue(images)); err != nil {
		return err
	}
	return defineValue(h.rt, ctxObj, "axonhub", engine.ObjectValue(axonhub))
}

func (h *hostCall) imagesGenerate(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
	if err := h.enter(false); err != nil {
		return moejs.Undefined(), err
	}
	if err := h.requirePermission(permImages); err != nil {
		return moejs.Undefined(), err
	}
	if h.manager == nil {
		return moejs.Undefined(), h.fail(hostInternal, "plugin manager is unavailable")
	}
	generator := h.manager.imageGenerator()
	if generator == nil {
		return moejs.Undefined(), h.fail(hostUnavailable, "image generation is not available")
	}
	opts, err := h.optionsAt(args, 0)
	if err != nil {
		return moejs.Undefined(), err
	}
	if opts.IsUndefined() {
		return moejs.Undefined(), h.fail(hostInvalidArgument, "options are required")
	}

	model, err := h.requireOptionString(opts, "model")
	if err != nil {
		return moejs.Undefined(), err
	}
	prompt, err := h.requireOptionString(opts, "prompt")
	if err != nil {
		return moejs.Undefined(), err
	}
	size, err := h.optionString(opts, "size")
	if err != nil {
		return moejs.Undefined(), err
	}
	quality, err := h.optionString(opts, "quality")
	if err != nil {
		return moejs.Undefined(), err
	}
	outputFormat, err := h.optionString(opts, "outputFormat")
	if err != nil {
		return moejs.Undefined(), err
	}
	image, err := h.optionString(opts, "image")
	if err != nil {
		return moejs.Undefined(), err
	}
	storageID, err := h.optionWhole(opts, "storageId")
	if err != nil {
		return moejs.Undefined(), err
	}
	if ImageGenerationInProgress(h.ctx) {
		return moejs.Undefined(), h.fail(hostInvalidState, "image generation is already running for this request")
	}

	images, err := generator.GenerateImages(WithImageGenerationInProgress(h.ctx), ImageGenerateRequest{
		Model:        strings.TrimSpace(model),
		Prompt:       strings.TrimSpace(prompt),
		Size:         strings.TrimSpace(size),
		Quality:      strings.TrimSpace(quality),
		OutputFormat: strings.TrimSpace(outputFormat),
		Image:        strings.TrimSpace(image),
		StorageID:    storageID,
	})
	if err != nil {
		return moejs.Undefined(), h.fail(hostUnavailable, "image generation failed: "+err.Error())
	}
	items := make([]map[string]any, 0, len(images))
	for _, image := range images {
		items = append(items, map[string]any{
			"path":        image.Path,
			"url":         image.URL,
			"contentType": image.ContentType,
			"bytes":       image.Bytes,
		})
	}
	return h.rt.FromGo(map[string]any{"items": items})
}

// optionWhole reads an optional positive integer from an options object. An
// absent or null value yields zero.
func (h *hostCall) optionWhole(opts moejs.Value, field string) (int, error) {
	if opts.IsUndefined() {
		return 0, nil
	}
	value, err := h.rt.Get(opts, field)
	if err != nil {
		return 0, err
	}
	if value.IsUndefined() || value.IsNull() {
		return 0, nil
	}
	number, ok := finiteNumber(value)
	if !ok || number != math.Trunc(number) || number < 1 || number > float64(math.MaxInt) {
		return 0, h.fail(hostInvalidArgument, field+" must be a positive integer")
	}
	return int(number), nil
}

// requireOptionString reads a required string property from an options object.
func (h *hostCall) requireOptionString(opts moejs.Value, field string) (string, error) {
	value, err := h.rt.Get(opts, field)
	if err != nil {
		return "", err
	}
	if value.IsUndefined() {
		return "", h.fail(hostInvalidArgument, field+" is required")
	}
	if !value.IsString() {
		return "", h.fail(hostInvalidArgument, field+" must be a string")
	}
	text := strings.TrimSpace(value.AsString().GoString())
	if text == "" {
		return "", h.fail(hostInvalidArgument, field+" is required")
	}
	return text, nil
}
