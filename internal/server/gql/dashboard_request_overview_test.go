package gql

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestDashboardRequestOverviewByCalendarPeriod(t *testing.T) {
	resetDashboardQueryCache()
	t.Cleanup(resetDashboardQueryCache)
	fx := newPluginEndpointFixture(t, "dashboard_request_overview")
	fx.db.User.UpdateOneID(fx.readerID).SetScopes([]string{"read_dashboard"}).ExecX(fx.setupCtx)
	project := fx.db.Project.Query().OnlyX(fx.setupCtx)

	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	require.NoError(t, biz.NewSystemService(biz.SystemServiceParams{Ent: fx.db}).SetGeneralSettings(
		fx.setupCtx, biz.SystemGeneralSettings{CurrencyCode: "USD", Timezone: "Asia/Shanghai"}))
	periods := xtime.GetCalendarPeriods(loc)
	lastMonth := periods.ThisMonth.Start.In(loc).AddDate(0, -1, 0).UTC()
	samples := []struct {
		createdAt time.Time
		status    request.Status
	}{
		{periods.Today.Start, request.StatusCompleted},
		{periods.Today.Start, request.StatusFailed},
		{periods.Today.Start, request.StatusPending},
		{periods.Today.Start, request.StatusProcessing},
		{periods.Today.Start, request.StatusCanceled},
		{periods.Today.Start.Add(-time.Second), request.StatusCompleted},
		{periods.ThisWeek.Start, request.StatusFailed},
		{periods.ThisWeek.Start.Add(-time.Second), request.StatusCompleted},
		{periods.ThisMonth.Start, request.StatusCompleted},
		{periods.ThisMonth.Start.Add(-time.Second), request.StatusFailed},
		{lastMonth, request.StatusCompleted},
		{lastMonth.Add(-time.Second), request.StatusFailed},
		{periods.Today.End, request.StatusCompleted},
		{periods.ThisWeek.End, request.StatusCompleted},
		{periods.ThisMonth.End, request.StatusCompleted},
	}
	for i, sample := range samples {
		req := fx.db.Request.Create().SetProjectID(project.ID).
			SetModelID("fixture-model").SetRequestBody([]byte(`{}`)).SetStream(false).
			SetStatus(sample.status).SetCreatedAt(sample.createdAt).SaveX(fx.setupCtx)
		if sample.status == request.StatusCompleted {
			fx.db.UsageLog.Create().SetProjectID(project.ID).SetChannelID(fx.channelID).
				SetRequestID(req.ID).SetModelID("fixture-model").SetCreatedAt(sample.createdAt).
				SetPromptTokens(int64(i + 1)).SetCompletionTokens(10).SetTotalTokens(int64(i + 11)).
				SaveX(fx.setupCtx)
		}
	}

	install, err := fx.manager.Install(fx.setupCtx, pluginEndpointZip(t, "acme.dashboard-periods", []string{"read_dashboard"}, true), nil, nil)
	require.NoError(t, err)
	require.NoError(t, fx.manager.Enable(fx.setupCtx, install.Plugin.ID, []string{"read_dashboard"}, nil))

	for _, tt := range []struct {
		window   string
		current  *xtime.Period
		previous *xtime.Period
	}{
		{window: "allTime"},
		{window: "month", current: &periods.ThisMonth, previous: &xtime.Period{Start: lastMonth, End: periods.ThisMonth.Start}},
		{window: "week", current: &periods.ThisWeek, previous: &periods.LastWeek},
		{window: "day", current: &periods.Today, previous: &xtime.Period{Start: periods.Today.Start.In(loc).AddDate(0, 0, -1).UTC(), End: periods.Today.Start}},
	} {
		t.Run(tt.window, func(t *testing.T) {
			total, completed, failed, previous, tokens := 0, 0, 0, 0, 0
			inPeriod := func(at time.Time, p *xtime.Period) bool {
				return p == nil || (!at.Before(p.Start) && at.Before(p.End))
			}
			for i, sample := range samples {
				if inPeriod(sample.createdAt, tt.current) {
					total++
					if sample.status == request.StatusCompleted {
						completed++
						tokens += i + 11
					}
					if sample.status == request.StatusFailed {
						failed++
					}
				}
				if tt.previous != nil && inPeriod(sample.createdAt, tt.previous) {
					previous++
				}
			}
			query := `{ dashboardRequestOverview(timeWindow: "` + tt.window + `") { totalRequests completedRequests failedRequests previousPeriodRequests } }`
			_, payload, raw := fx.postAdmin(fx.ownerToken, query)
			require.NotContains(t, payload, "errors", raw)
			stats := payload["data"].(map[string]any)["dashboardRequestOverview"].(map[string]any)
			require.Equal(t, float64(total), stats["totalRequests"], raw)
			require.Equal(t, float64(completed), stats["completedRequests"], raw)
			require.Equal(t, float64(failed), stats["failedRequests"], raw)
			if tt.previous == nil {
				require.Nil(t, stats["previousPeriodRequests"])
			} else {
				require.Equal(t, float64(previous), stats["previousPeriodRequests"], raw)
			}
			// A delegated dashboard reader can read the aggregate, never the raw rows.
			_, payload, raw = fx.postPlugin(fx.readerToken, "acme.dashboard-periods", query)
			require.NotContains(t, payload, "errors", raw)
			require.Equal(t, stats, payload["data"].(map[string]any)["dashboardRequestOverview"])
			_, payload, raw = fx.postPlugin(fx.writerToken, "acme.dashboard-periods", query)
			require.Contains(t, payload, "errors", raw)

			projectQuery := `{ dashboardProjectStats(timeWindow: "` + tt.window + `") { id requestCount totalTokens } }`
			_, payload, raw = fx.postAdmin(fx.ownerToken, projectQuery)
			require.NotContains(t, payload, "errors", raw)
			projectRows := payload["data"].(map[string]any)["dashboardProjectStats"].([]any)
			require.Len(t, projectRows, 1, raw)
			projectStats := projectRows[0].(map[string]any)
			require.Equal(t, float64(completed), projectStats["requestCount"], raw)
			require.Equal(t, float64(tokens), projectStats["totalTokens"], raw)
			_, payload, raw = fx.postPlugin(fx.readerToken, "acme.dashboard-periods", projectQuery)
			require.NotContains(t, payload, "errors", raw)
			require.Equal(t, projectRows, payload["data"].(map[string]any)["dashboardProjectStats"])
			_, payload, raw = fx.postPlugin(fx.writerToken, "acme.dashboard-periods", projectQuery)
			require.Contains(t, payload, "errors", raw)
		})
	}
	_, payload, raw := fx.postPlugin(fx.readerToken, "acme.dashboard-periods", `{ requests(first: 1) { edges { node { id } } } }`)
	require.Contains(t, payload, "errors", raw)
}

func TestDashboardRequestPeriodsUseLocalCalendarBoundaries(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	periods := xtime.GetCalendarPeriods(loc)
	day, yesterday := dashboardRequestPeriods("day", loc)
	require.Equal(t, periods.Today.Start, day.Start)
	require.Equal(t, 0, yesterday.Start.In(loc).Hour())
	require.Equal(t, day.Start, yesterday.End)
	month, lastMonth := dashboardRequestPeriods("month", loc)
	require.Equal(t, periods.ThisMonth.Start, month.Start)
	require.Equal(t, 1, lastMonth.Start.In(loc).Day())
	require.Equal(t, 0, lastMonth.Start.In(loc).Hour())
	require.Equal(t, month.Start, lastMonth.End)
	all, prior := dashboardRequestPeriods("allTime", loc)
	require.Nil(t, all)
	require.Nil(t, prior)
}
