// Purpose: Filter channel candidates using upstream model input capabilities.
// Related files:
//   internal/server/biz/catalog.go
//   internal/server/orchestrator/candidates.go
// Rules:
//   .agents/rules/go-general.md
// Notes:
//   Unknown catalog capability data must preserve existing routing behavior.

package orchestrator

import (
	"context"
	"strings"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

// ModelInputModalitySource resolves the input modalities a model is known to
// accept from model catalog capability metadata. The boolean result reports
// whether the catalog has any capability data for the model at all.
type ModelInputModalitySource interface {
	ModelInputModalities(modelID string) (map[string]struct{}, bool)
}

// modalityRequirement describes one content modality carried by a request and
// the catalog modality identifiers that satisfy it.
type modalityRequirement struct {
	feature string
	accepts []string
}

// requestModalityRequirements derives the modality requirements imposed by the
// content carried in the request. Requests without any such content yield no
// requirements and skip capability filtering entirely.
func requestModalityRequirements(req *llm.Request) []modalityRequirement {
	features := detectRequestContentFeatures(req)

	var requirements []modalityRequirement

	if features.hasImage {
		requirements = append(requirements, modalityRequirement{feature: "image", accepts: []string{"image"}})
	}

	if features.hasVideo {
		requirements = append(requirements, modalityRequirement{feature: "video", accepts: []string{"video"}})
	}

	if features.hasDocument {
		requirements = append(requirements, modalityRequirement{feature: "document", accepts: []string{"pdf", "document"}})
	}

	if features.hasAudio {
		requirements = append(requirements, modalityRequirement{feature: "audio", accepts: []string{"audio"}})
	}

	return requirements
}

// filterCandidatesByUnsupportedModality drops candidates whose upstream models
// are all known from catalog metadata to lack one of the input modalities the
// request carries. Models without capability data never cause a skip, so
// custom or self-hosted upstreams keep their existing behavior.
func filterCandidatesByUnsupportedModality(
	ctx context.Context,
	req *llm.Request,
	candidates []*ChannelModelsCandidate,
	requirements []modalityRequirement,
	source ModelInputModalitySource,
) []*ChannelModelsCandidate {
	filtered := make([]*ChannelModelsCandidate, 0, len(candidates))
	skipped := make([]string, 0)

	for _, candidate := range candidates {
		if candidate == nil || candidate.Channel == nil {
			continue
		}

		if modelsKnownUnsupported(candidate.Models, requirements, source) {
			skipped = append(skipped, candidate.Channel.Name)
			continue
		}

		filtered = append(filtered, candidate)
	}

	if len(skipped) > 0 && log.DebugEnabled(ctx) {
		features := make([]string, 0, len(requirements))
		for _, requirement := range requirements {
			features = append(features, requirement.feature)
		}

		log.Debug(ctx, "skipped candidates without requested input modality",
			log.String("model", req.Model),
			log.Any("request_modalities", features),
			log.Any("skipped_channels", skipped),
		)
	}

	return filtered
}

// modelsKnownUnsupported reports whether every model entry of a candidate is
// known to lack at least one requested modality. An empty or unknown entry
// keeps the candidate.
func modelsKnownUnsupported(models []biz.ChannelModelEntry, requirements []modalityRequirement, source ModelInputModalitySource) bool {
	if len(models) == 0 {
		return false
	}

	for _, entry := range models {
		modalities, known := source.ModelInputModalities(entryModelID(entry))
		if !known {
			return false
		}

		if modalitySetSatisfies(modalities, requirements) {
			return false
		}
	}

	return true
}

func modalitySetSatisfies(modalities map[string]struct{}, requirements []modalityRequirement) bool {
	for _, requirement := range requirements {
		satisfied := false

		for _, accepted := range requirement.accepts {
			if _, ok := modalities[accepted]; ok {
				satisfied = true
				break
			}
		}

		if !satisfied {
			return false
		}
	}

	return true
}

func entryModelID(entry biz.ChannelModelEntry) string {
	if modelID := strings.TrimSpace(entry.ActualModel); modelID != "" {
		return modelID
	}

	return strings.TrimSpace(entry.RequestModel)
}

// candidateModalitySupport reports which input modalities the upstream models
// of a candidate are known to support. It backs association `when` conditions
// that reference model capabilities; a modality without catalog data evaluates
// as false.
type candidateModalitySupport struct {
	image    bool
	video    bool
	document bool
	audio    bool
}

func resolveCandidateModalitySupport(source ModelInputModalitySource, models []biz.ChannelModelEntry) candidateModalitySupport {
	var support candidateModalitySupport
	if source == nil {
		return support
	}

	for _, entry := range models {
		modalities, known := source.ModelInputModalities(entryModelID(entry))
		if !known {
			continue
		}

		if _, ok := modalities["image"]; ok {
			support.image = true
		}

		if _, ok := modalities["video"]; ok {
			support.video = true
		}

		if _, ok := modalities["pdf"]; ok {
			support.document = true
		}

		if _, ok := modalities["document"]; ok {
			support.document = true
		}

		if _, ok := modalities["audio"]; ok {
			support.audio = true
		}
	}

	return support
}
