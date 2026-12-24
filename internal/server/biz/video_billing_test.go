// 职责: 验证异步视频任务结算的幂等性、按次/按秒计价与价格快照。
// 关联文件:
//
//	internal/server/biz/video_billing.go
//	internal/server/biz/cost_calc.go

package biz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

type videoBillingFixture struct {
	client         *ent.Client
	ctx            context.Context
	requestSvc     *RequestService
	videoSvc       *VideoService
	channelService *ChannelService
	channelRow     *ent.Channel
	channelPrice   objects.ModelPrice
}

func newVideoBillingFixture(t *testing.T, baseURL string) videoBillingFixture {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	systemService := NewSystemService(SystemServiceParams{CacheConfig: xcache.Config{}, Ent: client})
	channelService := NewChannelServiceForTest(client)

	channelRow, err := client.Channel.Create().
		SetName(t.Name()).
		SetType(channel.TypeZenmux).
		SetBaseURL(baseURL).
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"video-model"}).
		SetDefaultTestModel("video-model").
		Save(ctx)
	require.NoError(t, err)

	price := objects.ModelPrice{Items: []objects.ModelPriceItem{
		{
			ItemCode: objects.PriceItemCodeRequests,
			Pricing:  objects.Pricing{Mode: objects.PricingModeFlatFee, FlatFee: lo.ToPtr(decimal.RequireFromString("0.5"))},
		},
		{
			ItemCode: objects.PriceItemCodeVideoMilliseconds,
			Pricing:  objects.Pricing{Mode: objects.PricingModeUsagePerUnit, UsagePerUnit: lo.ToPtr(decimal.RequireFromString("0.1"))},
		},
	}}

	_, err = client.ChannelModelPrice.Create().
		SetChannelID(channelRow.ID).
		SetModelID("video-model").
		SetReferenceID("video-ref").
		SetPrice(price).
		Save(ctx)
	require.NoError(t, err)

	enabled, err := channelService.buildChannelWithTransformer(channelRow)
	require.NoError(t, err)
	channelService.preloadModelPrices(ctx, enabled)
	channelService.SetEnabledChannelsForTest([]*Channel{enabled})

	usageLogService := NewUsageLogService(client, systemService, channelService)
	requestService := NewRequestService(
		client,
		systemService.CacheConfig,
		systemService,
		usageLogService,
		&DataStorageService{AbstractService: &AbstractService{}, SystemService: systemService, Cache: xcache.NewFromConfig[ent.DataStorage](systemService.CacheConfig)},
		NewLiveStreamRegistry(),
	)

	return videoBillingFixture{
		client:         client,
		ctx:            ctx,
		requestSvc:     requestService,
		videoSvc:       NewVideoService(channelService, requestService),
		channelService: channelService,
		channelRow:     channelRow,
		channelPrice:   price,
	}
}

func (f videoBillingFixture) createTask(t *testing.T) *ent.Request {
	t.Helper()

	return f.createTaskWithBody(t, `{"model":"video-model","seconds":"4"}`)
}

func (f videoBillingFixture) createTaskWithBody(t *testing.T, body string) *ent.Request {
	t.Helper()

	task, err := f.client.Request.Create().
		SetProjectID(1).
		SetModelID("video-model").
		SetFormat(llm.APIFormatOpenAIVideo.String()).
		SetRequestBody(objects.JSONRawMessage(body)).
		SetStatus(request.StatusProcessing).
		SetChannelID(f.channelRow.ID).
		SetExternalID("provider-task").
		Save(f.ctx)
	require.NoError(t, err)

	_, err = f.client.RequestExecution.Create().
		SetRequestID(task.ID).
		SetChannelID(f.channelRow.ID).
		SetModelID("video-model").
		SetFormat(llm.APIFormatOpenAIVideo.String()).
		SetExternalID("provider-task").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		Save(f.ctx)
	require.NoError(t, err)

	return task
}

func (f videoBillingFixture) setResponse(t *testing.T, task *ent.Request, body string) {
	t.Helper()

	_, err := f.client.Request.UpdateOneID(task.ID).SetResponseBody(objects.JSONRawMessage(body)).Save(f.ctx)
	require.NoError(t, err)
}

func (f videoBillingFixture) usageLogs(t *testing.T) []*ent.UsageLog {
	t.Helper()

	logs, err := f.client.UsageLog.Query().All(f.ctx)
	require.NoError(t, err)

	return logs
}

func TestSettleVideoBillingBillsSucceededTaskOnce(t *testing.T) {
	fixture := newVideoBillingFixture(t, "https://example.invalid")
	task := fixture.createTask(t)

	snapshot := objects.VideoBillingSnapshot{ModelID: "video-model", Price: &fixture.channelPrice, ReferenceID: "video-ref"}
	require.NoError(t, fixture.requestSvc.SetVideoBillingSnapshot(fixture.ctx, task, &snapshot))

	fixture.setResponse(t, task, `{"id":"provider-task","status":"running"}`)
	settled, err := fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.False(t, settled)
	require.Empty(t, fixture.usageLogs(t))

	// The provider duration wins over the requested 4 seconds: 0.5 + 3.4 * 0.1.
	fixture.setResponse(t, task, `{"id":"provider-task","status":"succeeded","duration":"3.4"}`)
	settled, err = fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.True(t, settled)

	logs := fixture.usageLogs(t)
	require.Len(t, logs, 1)
	require.Equal(t, "video-ref", logs[0].CostPriceReferenceID)
	require.NotNil(t, logs[0].TotalCost)
	require.InDelta(t, 0.84, *logs[0].TotalCost, 1e-9)
	require.Len(t, logs[0].CostItems, 2)
	require.EqualValues(t, 3400, logs[0].CostItems[1].Quantity)

	settled, err = fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.False(t, settled, "a settled task must never be billed twice")
	require.Len(t, fixture.usageLogs(t), 1)
}

func TestSettleVideoBillingFallsBackToRequestedSeconds(t *testing.T) {
	fixture := newVideoBillingFixture(t, "https://example.invalid")
	task := fixture.createTask(t)

	snapshot := objects.VideoBillingSnapshot{ModelID: "video-model", Price: &fixture.channelPrice, ReferenceID: "video-ref"}
	require.NoError(t, fixture.requestSvc.SetVideoBillingSnapshot(fixture.ctx, task, &snapshot))

	// Without a provider duration the accepted request seconds apply: 0.5 + 4 * 0.1.
	fixture.setResponse(t, task, `{"id":"provider-task","status":"succeeded"}`)
	settled, err := fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.True(t, settled)

	logs := fixture.usageLogs(t)
	require.Len(t, logs, 1)
	require.InDelta(t, 0.9, *logs[0].TotalCost, 1e-9)
	require.EqualValues(t, 4000, logs[0].CostItems[1].Quantity)
}

func TestSettleVideoBillingDoesNotChargeFailedTask(t *testing.T) {
	fixture := newVideoBillingFixture(t, "https://example.invalid")
	task := fixture.createTask(t)

	snapshot := objects.VideoBillingSnapshot{ModelID: "video-model", Price: &fixture.channelPrice, ReferenceID: "video-ref"}
	require.NoError(t, fixture.requestSvc.SetVideoBillingSnapshot(fixture.ctx, task, &snapshot))

	fixture.setResponse(t, task, `{"id":"provider-task","status":"failed","error":{"code":"generation_failed","message":"failed"}}`)
	settled, err := fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.True(t, settled, "a failed terminal task is closed even though it is not billed")
	require.Empty(t, fixture.usageLogs(t))

	stored, err := fixture.client.Request.Get(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.False(t, stored.VideoBillingPending)
}

func TestSettleVideoBillingWaitsForMissingDuration(t *testing.T) {
	fixture := newVideoBillingFixture(t, "https://example.invalid")
	task := fixture.createTaskWithBody(t, `{"model":"video-model"}`)

	snapshot := objects.VideoBillingSnapshot{ModelID: "video-model", Price: &fixture.channelPrice, ReferenceID: "video-ref"}
	require.NoError(t, fixture.requestSvc.SetVideoBillingSnapshot(fixture.ctx, task, &snapshot))

	// A per-second price without any duration cannot be billed yet: the task must
	// stay pending instead of recording a zero-cost usage log.
	fixture.setResponse(t, task, `{"id":"provider-task","status":"succeeded"}`)

	settled, err := fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.Error(t, err)
	require.False(t, settled)
	require.Empty(t, fixture.usageLogs(t))

	stored, err := fixture.client.Request.Get(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.True(t, stored.VideoBillingPending)

	// Once the provider reports a duration the task settles.
	fixture.setResponse(t, task, `{"id":"provider-task","status":"succeeded","duration":"4"}`)

	settled, err = fixture.videoSvc.SettleVideoBilling(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.True(t, settled)
	require.Len(t, fixture.usageLogs(t), 1)
}

func TestSettlePendingVideoBillingPollsAndSettles(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"provider-task","status":"completed","seconds":"3.4"}`))
	}))
	t.Cleanup(server.Close)

	fixture := newVideoBillingFixture(t, server.URL)
	fixture.channelService.httpClient = httpclient.NewHttpClientWithClient(server.Client())

	task := fixture.createTask(t)
	require.NoError(t, fixture.requestSvc.SetVideoBillingSnapshot(fixture.ctx, task, nil))

	// The client stopped polling; the scan polls and settles the task.
	require.NoError(t, fixture.videoSvc.SettlePendingVideoBilling(fixture.ctx))

	logs := fixture.usageLogs(t)
	require.Len(t, logs, 1)

	stored, err := fixture.client.Request.Get(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.False(t, stored.VideoBillingPending)
	require.Equal(t, request.StatusCompleted, stored.Status)
	require.Contains(t, string(stored.ResponseBody), `"succeeded"`)
}
