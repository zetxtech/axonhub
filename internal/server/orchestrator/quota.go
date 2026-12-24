package orchestrator

import (
	"context"
	"net/http"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/pipeline"
)

// enforceQuota rejects a request as soon as the API key profile or the project
// it belongs to is already at its quota. The cost estimate of the request is
// held later, right before the provider call.
func enforceQuota(inbound *PersistentInboundTransformer, quotaService *biz.QuotaService) pipeline.Middleware {
	return pipeline.OnLlmRequest("enforce-quota", func(ctx context.Context, llmRequest *llm.Request) (*llm.Request, error) {
		if quotaService == nil {
			return llmRequest, nil
		}

		state := inbound.state

		apiKey := state.APIKey
		if apiKey == nil {
			return llmRequest, nil
		}

		if profile := apiKey.GetActiveProfile(); profile != nil && profile.Quota != nil {
			result, err := quotaService.CheckAPIKeyQuota(ctx, apiKey.ID, profile.Quota)
			if err != nil {
				return nil, err
			}

			if !result.Allowed {
				logQuotaExceeded(ctx, "api key quota exceeded", apiKey.ID, result, log.String("profile_name", profile.Name))

				inbound.publishAPIKeyQuotaExceeded(ctx, llmRequest, profile.Name, result.Window)

				return nil, quotaExceededError(ctx, result.Message)
			}
		}

		if projectID := quotaProjectID(state); projectID != 0 {
			quota, err := quotaService.ProjectQuota(ctx, projectID)
			if err != nil {
				return nil, err
			}

			if quota != nil {
				result, err := quotaService.CheckProjectQuota(ctx, projectID, quota)
				if err != nil {
					return nil, err
				}

				if !result.Allowed {
					logQuotaExceeded(ctx, "project quota exceeded", apiKey.ID, result, log.Int("project_id", projectID))

					inbound.publishProjectQuotaExceeded(ctx, llmRequest, result.Window)

					return nil, quotaExceededError(ctx, result.Message)
				}
			}
		}

		return llmRequest, nil
	})
}

// quotaProjectID returns the project whose quota a request must fit: the
// project owning the API key, or the project recorded on the request.
func quotaProjectID(state *PersistenceState) int {
	if state == nil {
		return 0
	}

	if state.APIKey != nil && state.APIKey.ProjectID != 0 {
		return state.APIKey.ProjectID
	}

	if state.Request != nil {
		return state.Request.ProjectID
	}

	return 0
}

func logQuotaExceeded(ctx context.Context, message string, apiKeyID int, result biz.QuotaCheckResult, fields ...log.Field) {
	fields = append([]log.Field{
		log.Int("api_key_id", apiKeyID),
		log.String("message", result.Message),
	}, fields...)

	if result.Window.Start != nil {
		fields = append(fields, log.Time("window_start", *result.Window.Start))
	}

	if result.Window.End != nil {
		fields = append(fields, log.Time("window_end", *result.Window.End))
	}

	if requestID, _ := contexts.GetRequestID(ctx); requestID != "" {
		fields = append(fields, log.String("request_id", requestID))
	}

	log.Info(ctx, message, fields...)
}

func quotaExceededError(ctx context.Context, message string) error {
	requestID, _ := contexts.GetRequestID(ctx)

	return &llm.ResponseError{
		StatusCode: http.StatusForbidden,
		Detail: llm.ErrorDetail{
			Code:      "quota_exceeded",
			Message:   message,
			Type:      "quota_exceeded_error",
			RequestID: requestID,
		},
	}
}
