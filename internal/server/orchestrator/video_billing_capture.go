// 职责: 在异步视频任务发往上游前冻结价格快照，并标记该任务等待结算。
// 关联文件:
//
//	internal/server/biz/video_billing.go
//	internal/server/orchestrator/quota_reservation.go
//
// 注意事项: 快照只写一次；创建失败时在 OnProcessEnd 清除待结算标记。

package orchestrator

import (
	"context"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
)

type videoBillingMiddleware struct {
	pipeline.DummyMiddleware

	inbound         *PersistentInboundTransformer
	usageLogService *biz.UsageLogService

	captured bool
}

// captureVideoBilling freezes the price of an asynchronous video task before it
// is sent to the provider, so the later settlement bills the accepted price and
// the billing scan knows the task is awaiting a terminal state.
func captureVideoBilling(inbound *PersistentInboundTransformer, usageLogService *biz.UsageLogService) pipeline.Middleware {
	return &videoBillingMiddleware{
		inbound:         inbound,
		usageLogService: usageLogService,
	}
}

func (m *videoBillingMiddleware) Name() string {
	return "capture-video-billing"
}

func (m *videoBillingMiddleware) OnOutboundRawRequest(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	state := m.inbound.state
	if m.usageLogService == nil || m.captured || state == nil || state.Request == nil || state.LlmRequest == nil {
		return request, nil
	}

	if state.LlmRequest.RequestType != llm.RequestTypeVideo {
		return request, nil
	}

	m.captured = true

	var snapshot *objects.VideoBillingSnapshot

	if channel, model := currentPriceTarget(state); channel != nil {
		if price, referenceID, ok := m.usageLogService.ResolveModelPrice(ctx, channel.ID, model); ok {
			snapshot = &objects.VideoBillingSnapshot{
				ModelID:     model,
				Price:       &price,
				ReferenceID: referenceID,
			}
		}
	}

	err := state.RequestService.SetVideoBillingSnapshot(ctx, state.Request, snapshot)
	if err != nil {
		log.Warn(ctx, "failed to capture video billing snapshot",
			log.Int("request_id", state.Request.ID),
			log.Cause(err))
	}

	return request, nil
}

func (m *videoBillingMiddleware) OnInboundRawResponse(_ context.Context, response *httpclient.Response) (*httpclient.Response, error) {
	state := m.inbound.state
	if state != nil && state.LlmRequest != nil && state.LlmRequest.RequestType == llm.RequestTypeVideo {
		state.VideoBillingAccepted = true
	}

	return response, nil
}

// OnProcessEnd clears the settlement marker when the provider never accepted
// the task, so the billing scan does not chase a task that does not exist.
func (m *videoBillingMiddleware) OnProcessEnd() {
	state := m.inbound.state
	if !m.captured || state == nil || state.Request == nil || state.VideoBillingAccepted {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := state.RequestService.ClearVideoBillingPending(ctx, state.Request.ID)
	if err != nil {
		log.Warn(context.Background(), "failed to clear the video billing marker",
			log.Int("request_id", state.Request.ID),
			log.Cause(err))
	}
}
