// 职责: 在请求发往上游前，预估本次费用并预占费用配额（API Key profile 与项目两级）。
// 关联文件:
//
//	internal/server/biz/quota.go
//	internal/server/biz/cost_calc.go
//	internal/server/orchestrator/quota.go
//	internal/server/orchestrator/video_billing_capture.go
//
// 注意事项: 预占只是下限估算，按请求维度幂等更新；异步视频任务保留到结算或过期。

package orchestrator

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
)

// Quota reservations for synchronous requests live only for the duration of the
// request; asynchronous video tasks keep theirs until settlement.
const (
	syncQuotaReservationTTL  = time.Hour
	asyncQuotaReservationTTL = biz.MaxQuotaReservationTTL
)

// quotaReservation captures the pre-charge held for one request.
type quotaReservation struct {
	cost  decimal.Decimal
	async bool
}

type quotaReservationMiddleware struct {
	pipeline.DummyMiddleware

	inbound         *PersistentInboundTransformer
	quotaService    *biz.QuotaService
	usageLogService *biz.UsageLogService

	reservation *quotaReservation
}

// reserveEstimatedQuota holds the estimated cost of a request against every
// cost quota it is charged to - the API key profile and the project - before
// the provider call, so concurrent requests and asynchronous charges cannot
// overshoot a quota while their usage is still unwritten.
func reserveEstimatedQuota(
	inbound *PersistentInboundTransformer,
	quotaService *biz.QuotaService,
	usageLogService *biz.UsageLogService,
) pipeline.Middleware {
	return &quotaReservationMiddleware{
		inbound:         inbound,
		quotaService:    quotaService,
		usageLogService: usageLogService,
	}
}

func (m *quotaReservationMiddleware) Name() string {
	return "reserve-estimated-quota"
}

func (m *quotaReservationMiddleware) OnOutboundRawRequest(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	state := m.inbound.state
	if m.quotaService == nil || m.usageLogService == nil ||
		state == nil || state.APIKey == nil || state.Request == nil || state.LlmRequest == nil {
		return request, nil
	}

	// A retry or a channel switch reuses the reservation taken for the first
	// attempt, so the check never counts this request against itself.
	if m.reservation != nil {
		return request, nil
	}

	profile := state.APIKey.GetActiveProfile()

	projectID := quotaProjectID(state)

	projectQuota, err := m.quotaService.ProjectQuota(ctx, projectID)
	if err != nil {
		return nil, err
	}

	keyCostQuota := profile != nil && profile.Quota != nil && profile.Quota.Cost != nil
	projectCostQuota := projectQuota != nil && projectQuota.Cost != nil

	if !keyCostQuota && !projectCostQuota {
		return request, nil
	}

	estimate := m.estimateRequestCost(ctx, state)
	if estimate.LessThanOrEqual(decimal.Zero) {
		return request, nil
	}

	if keyCostQuota {
		result, err := m.quotaService.CheckAPIKeyQuotaWithExtra(ctx, state.APIKey.ID, profile.Quota, estimate)
		if err != nil {
			return nil, err
		}

		if !result.Allowed {
			logQuotaExceeded(ctx, "api key quota exceeded", state.APIKey.ID, result, log.String("profile_name", profile.Name))

			m.inbound.publishAPIKeyQuotaExceeded(ctx, state.LlmRequest, profile.Name, result.Window)

			return nil, quotaExceededError(ctx, result.Message)
		}
	}

	if projectCostQuota {
		result, err := m.quotaService.CheckProjectQuotaWithExtra(ctx, projectID, projectQuota, estimate)
		if err != nil {
			return nil, err
		}

		if !result.Allowed {
			logQuotaExceeded(ctx, "project quota exceeded", state.APIKey.ID, result, log.Int("project_id", projectID))

			m.inbound.publishProjectQuotaExceeded(ctx, state.LlmRequest, result.Window)

			return nil, quotaExceededError(ctx, result.Message)
		}
	}

	async := state.LlmRequest.RequestType == llm.RequestTypeVideo
	ttl := syncQuotaReservationTTL
	if async {
		ttl = asyncQuotaReservationTTL
	}

	_, model := currentPriceTarget(state)

	err = m.quotaService.ReserveQuota(ctx, biz.ReserveQuotaParams{
		APIKeyID:  state.APIKey.ID,
		ProjectID: projectID,
		RequestID: state.Request.ID,
		Cost:      estimate,
		ModelID:   model,
		TTL:       ttl,
	})
	if err != nil {
		// The usage path still records the real cost; a failed reservation only
		// means this request was not pre-charged.
		log.Warn(ctx, "failed to reserve quota for request",
			log.Int("request_id", state.Request.ID),
			log.Cause(err))

		return request, nil
	}

	m.reservation = &quotaReservation{cost: estimate, async: async}

	log.Info(ctx, "reserved estimated request cost against quota",
		log.Int("api_key_id", state.APIKey.ID),
		log.Int("project_id", projectID),
		log.Int("request_id", state.Request.ID),
		log.String("cost", estimate.String()),
		log.Bool("async", async),
	)

	return request, nil
}

func (m *quotaReservationMiddleware) OnProcessEnd() {
	state := m.inbound.state
	if m.quotaService == nil || state == nil || state.Request == nil || m.reservation == nil {
		return
	}

	// Asynchronous tasks keep their reservation until they settle or expire.
	if m.reservation.async && state.VideoBillingAccepted {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := m.quotaService.ReleaseQuota(ctx, state.Request.ID); err != nil {
		log.Warn(context.Background(), "failed to release quota reservation",
			log.Int("request_id", state.Request.ID),
			log.Cause(err))
	}
}

// estimateRequestCost resolves the price of the candidate selected for this
// attempt and prices every quantity known before the provider responds.
func (m *quotaReservationMiddleware) estimateRequestCost(ctx context.Context, state *PersistenceState) decimal.Decimal {
	channel, model := currentPriceTarget(state)
	if channel == nil {
		return decimal.Zero
	}

	price, _, ok := m.usageLogService.ResolveModelPrice(ctx, channel.ID, model)
	if !ok {
		return decimal.Zero
	}

	total, _ := biz.EstimateRequestCost(price, estimateMetering(state.LlmRequest), time.Now())

	return total
}

// currentPriceTarget returns the channel and the actual upstream model of the
// current attempt, matching the model recorded on the request execution.
func currentPriceTarget(state *PersistenceState) (*biz.Channel, string) {
	if state == nil || state.CurrentCandidateIndex < 0 || state.CurrentCandidateIndex >= len(state.ChannelModelsCandidates) {
		return nil, ""
	}

	candidate := state.ChannelModelsCandidates[state.CurrentCandidateIndex]
	if candidate == nil {
		return nil, ""
	}

	model := ""
	if state.CurrentModelIndex >= 0 && state.CurrentModelIndex < len(candidate.Models) {
		model = candidate.Models[state.CurrentModelIndex].ActualModel
	}

	return candidate.Channel, model
}

// estimateMetering collects the billing quantities known when the request
// starts: it is one call, plus the video duration or TTS text when supplied.
func estimateMetering(request *llm.Request) *llm.MeteringUsage {
	if request == nil {
		return nil
	}

	metering := &llm.MeteringUsage{Requests: lo.ToPtr(int64(1))}

	if request.RequestType == llm.RequestTypeVideo && request.Video != nil && request.Video.Duration != nil {
		if duration, ok := parseSeconds(*request.Video.Duration); ok {
			ms := int64(duration * 1000)
			metering.VideoMilliseconds = &ms
		}
	}

	if request.DeepSeekTool != nil && request.DeepSeekTool.Kind == "tts" {
		if characters := llm.BillableCharacters(gjson.GetBytes(request.DeepSeekTool.Body, "text").String()); characters > 0 {
			metering.BillableCharacters = &characters
		}
	}

	return metering
}

func parseSeconds(value string) (float64, bool) {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || seconds <= 0 {
		return 0, false
	}

	return seconds, true
}
