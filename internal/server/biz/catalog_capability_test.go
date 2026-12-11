// Purpose: Verify catalog capability indexing and request-time model modality lookups.
// Related files:
//   internal/server/biz/catalog.go
// Rules:
//   .agents/rules/go-general.md

package biz

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestBuildModelInputModalityIndex(t *testing.T) {
	body := []byte(`{"providers":{
		"alpha":{"models":[
			{"id":"Alpha-Vision","modalities":{"input":["text","image"]}},
			{"id":"Alpha-Text","modalities":{"input":["text"]}}
		]},
		"beta":{"models":[
			{"id":"beta-vision","modalities":{"input":["video"]}},
			{"id":"ref-only","canonical_model_id":"inclusionai/upstream-model","modalities":{"input":["image","pdf"]}},
			{"id":"no-capability"}
		]}
	}}`)

	index := buildModelInputModalityIndex(body)

	require.Contains(t, index["alpha-vision"], "image")
	require.Contains(t, index["alpha-vision"], "text")
	require.Contains(t, index["beta-vision"], "video")
	require.NotContains(t, index["beta-vision"], "text")
	require.Contains(t, index["upstream-model"], "image")
	require.Contains(t, index["upstream-model"], "pdf")
	require.NotContains(t, index, "no-capability")
}

func TestCatalogServiceModelInputModalitiesUsesUnfilteredPayload(t *testing.T) {
	service := &CatalogService{holdTTL: time.Hour}
	t.Cleanup(service.Invalidate)
	body := []byte(`{"providers":{"alpha":{"models":[{"id":"Only-Vision","modalities":{"input":["text","image"]}}]}}}`)
	service.hold(false, body, catalogSourceUpstream, "", 0)

	modalities, known := service.ModelInputModalities("  only-vision ")
	require.True(t, known)
	require.Contains(t, modalities, "image")
	require.Contains(t, modalities, "text")

	_, known = service.ModelInputModalities("not-in-catalog")
	require.False(t, known)
}

func TestCatalogServiceModelInputModalitiesIgnoresFilteredPayload(t *testing.T) {
	service := &CatalogService{holdTTL: time.Hour}
	t.Cleanup(service.Invalidate)
	body := []byte(`{"providers":{"alpha":{"models":[{"id":"filtered-only-model","modalities":{"input":["image"]}}]}}}`)
	service.hold(true, body, catalogSourceUpstream, "", 0)

	_, known := service.ModelInputModalities("filtered-only-model")
	require.False(t, known)
}

func TestCatalogServiceModelInputModalitiesUsesBundledFallback(t *testing.T) {
	expected := buildModelInputModalityIndex(fallbackCatalogJSON())
	require.NotEmpty(t, expected)

	var modelID string
	gjson.GetBytes(catalogFallbackJSON, "providers").ForEach(func(_, provider gjson.Result) bool {
		provider.Get("models").ForEach(func(_, model gjson.Result) bool {
			id := model.Get("id").String()
			if len(expected[id]) > 0 {
				modelID = id
				return false
			}
			return true
		})
		return modelID == ""
	})
	require.NotEmpty(t, modelID)

	service := &CatalogService{}
	modalities, known := service.ModelInputModalities(modelID)
	require.True(t, known)
	require.Equal(t, expected[modelID], modalities)
}
