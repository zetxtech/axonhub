package biz

import (
	"context"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestQuotaService_AllTime_RequestCountExceeded(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	p, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	now := time.Now().UTC()
	apiKeyID := 1

	req1, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(now.Add(-2 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(req1.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetCreatedAt(now.Add(-2 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	req2, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(now.Add(-1 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(req2.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetCreatedAt(now.Add(-1 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)

	quota := &objects.APIKeyQuota{
		Requests: lo.ToPtr(int64(2)),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypeAllTime,
		},
	}

	res, err := svc.CheckAPIKeyQuota(ctx, apiKeyID, quota)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "requests quota exceeded")
}

func TestQuotaService_PastDuration_TotalTokensExceeded(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	p, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	now := time.Now().UTC()
	apiKeyID := 2

	reqInWindow, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(now.Add(-30 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(reqInWindow.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetSource(usagelog.SourceAPI).
		SetFormat("openai/chat_completions").
		SetPromptTokens(50).
		SetCompletionTokens(100).
		SetTotalTokens(150).
		SetTotalCost(1.0).
		SetCreatedAt(now.Add(-29 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	reqOutWindow, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(now.Add(-3 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(reqOutWindow.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetSource(usagelog.SourceAPI).
		SetFormat("openai/chat_completions").
		SetPromptTokens(10).
		SetCompletionTokens(10).
		SetTotalTokens(20).
		SetTotalCost(1.0).
		SetCreatedAt(now.Add(-3 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)
	quota := &objects.APIKeyQuota{
		TotalTokens: lo.ToPtr(int64(100)),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypePastDuration,
			PastDuration: &objects.APIKeyQuotaPastDuration{
				Value: 1,
				Unit:  objects.APIKeyQuotaPastDurationUnitHour,
			},
		},
	}

	res, err := svc.CheckAPIKeyQuota(ctx, apiKeyID, quota)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "total_tokens quota exceeded")
}

func TestQuotaService_PastDurationMinute_RequestCountExceeded(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	p, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	now := time.Now().UTC()
	apiKeyID := 10

	req, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(now.Add(-10 * time.Second)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(req.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetCreatedAt(now.Add(-10 * time.Second)).
		Save(ctx)
	require.NoError(t, err)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)
	quota := &objects.APIKeyQuota{
		Requests: lo.ToPtr(int64(1)),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypePastDuration,
			PastDuration: &objects.APIKeyQuotaPastDuration{
				Value: 1,
				Unit:  objects.APIKeyQuotaPastDurationUnitMinute,
			},
		},
	}

	res, err := svc.CheckAPIKeyQuota(ctx, apiKeyID, quota)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "requests quota exceeded")
}

func TestQuotaService_PastDurationMinute_IncludesUsageAtWindowEnd(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	p, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	windowEnd := time.Now().UTC()
	apiKeyID := 11

	req, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(windowEnd).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(req.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetTotalTokens(10).
		SetTotalCost(1.0).
		SetCreatedAt(windowEnd).
		Save(ctx)
	require.NoError(t, err)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)
	window := QuotaWindow{
		Start:        lo.ToPtr(windowEnd.Add(-1 * time.Minute)),
		End:          lo.ToPtr(windowEnd),
		EndInclusive: true,
	}

	count, err := svc.requestCount(ctx, quotaScope{apiKeyID: apiKeyID}, window)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	usage, err := svc.usageAgg(ctx, quotaScope{apiKeyID: apiKeyID}, window, true, true)
	require.NoError(t, err)
	require.Equal(t, int64(10), usage.TotalTokens)
	require.True(t, usage.TotalCost.Equal(decimal.NewFromFloat(1.0)))
}

func TestQuotaService_ProjectQuota_AggregatesAcrossKeys(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	projectA, err := client.Project.Create().
		SetName("project-a").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	projectB, err := client.Project.Create().
		SetName("project-b").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	now := time.Now().UTC()

	createUsage := func(projectID, apiKeyID int, cost float64) {
		req, err := client.Request.Create().
			SetProjectID(projectID).
			SetAPIKeyID(apiKeyID).
			SetModelID("m").
			SetFormat("openai/chat_completions").
			SetStatus(request.StatusCompleted).
			SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
			SetCreatedAt(now).
			Save(ctx)
		require.NoError(t, err)

		_, err = client.UsageLog.Create().
			SetRequestID(req.ID).
			SetAPIKeyID(apiKeyID).
			SetProjectID(projectID).
			SetChannelID(1).
			SetModelID("m").
			SetTotalTokens(10).
			SetTotalCost(cost).
			SetCreatedAt(now).
			Save(ctx)
		require.NoError(t, err)
	}

	// Two keys of project A, one key of project B.
	createUsage(projectA.ID, 1, 0.4)
	createUsage(projectA.ID, 2, 0.4)
	createUsage(projectB.ID, 3, 100)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)

	quota := &objects.APIKeyQuota{
		Cost: decimalPtr("1.0"),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypeAllTime,
		},
	}

	res, err := svc.CheckProjectQuota(ctx, projectA.ID, quota)
	require.NoError(t, err)
	require.True(t, res.Allowed, "0.8 of 1.0 is still within the project quota")

	res, err = svc.CheckProjectQuotaWithExtra(ctx, projectA.ID, quota, decimal.RequireFromString("0.3"))
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "cost quota exceeded")

	res, err = svc.CheckProjectQuota(ctx, projectB.ID, quota)
	require.NoError(t, err)
	require.False(t, res.Allowed, "the other project aggregates its own usage")

	requestsQuota := &objects.APIKeyQuota{
		Requests: lo.ToPtr(int64(2)),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypeAllTime,
		},
	}

	res, err = svc.CheckProjectQuota(ctx, projectA.ID, requestsQuota)
	require.NoError(t, err)
	require.False(t, res.Allowed, "both keys of the project count against two requests")

	// The recorded usage is readable for the admin UI.
	usage, err := svc.GetProjectQuota(ctx, projectA.ID, quota)
	require.NoError(t, err)
	require.Equal(t, int64(2), usage.Usage.RequestCount)
	require.True(t, usage.Usage.TotalCost.Equal(decimal.NewFromFloat(0.8)))
}

func TestQuotaService_ProjectQuotaLoadedFromProject(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	projects := NewProjectService(ProjectServiceParams{
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
		Ent:         client,
		UserCache:   NewUserCache(xcache.Config{Mode: xcache.ModeMemory}),
	})

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, projects)

	projectRow, err := client.Project.Create().
		SetName("with-quota").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	quota, err := svc.ProjectQuota(ctx, projectRow.ID)
	require.NoError(t, err)
	require.Nil(t, quota, "a project without a quota reports none")

	configured := &objects.APIKeyQuota{
		Cost: decimalPtr("5.0"),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
			CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
				Unit: objects.APIKeyQuotaCalendarDurationUnitMonth,
			},
		},
	}

	_, err = projects.UpdateProjectQuota(ctx, projectRow.ID, configured)
	require.NoError(t, err)

	quota, err = svc.ProjectQuota(ctx, projectRow.ID)
	require.NoError(t, err)
	require.NotNil(t, quota)
	require.True(t, quota.Cost.Equal(decimal.NewFromFloat(5.0)))

	// Clearing the quota removes it from the cached project as well.
	_, err = projects.UpdateProjectQuota(ctx, projectRow.ID, nil)
	require.NoError(t, err)

	quota, err = svc.ProjectQuota(ctx, projectRow.ID)
	require.NoError(t, err)
	require.Nil(t, quota)
}

func TestValidateProjectQuota(t *testing.T) {
	allTime := objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}

	require.Error(t, ValidateProjectQuota(objects.APIKeyQuota{Period: allTime}), "an empty quota is rejected")

	require.Error(t, ValidateProjectQuota(objects.APIKeyQuota{
		Requests: lo.ToPtr(int64(0)),
		Period:   allTime,
	}))

	require.Error(t, ValidateProjectQuota(objects.APIKeyQuota{
		Cost:   decimalPtr("0"),
		Period: allTime,
	}))

	require.Error(t, ValidateProjectQuota(objects.APIKeyQuota{
		Requests: lo.ToPtr(int64(10)),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypePastDuration,
		},
	}), "past_duration without a duration is rejected")

	require.NoError(t, ValidateProjectQuota(objects.APIKeyQuota{
		Requests: lo.ToPtr(int64(10)),
		Period:   allTime,
	}))
}

func TestQuotaWindow_PastDurationMinute(t *testing.T) {
	now := time.Date(2026, 1, 20, 1, 2, 3, 0, time.UTC)
	window, err := quotaWindow(now, objects.APIKeyQuotaPeriod{
		Type: objects.APIKeyQuotaPeriodTypePastDuration,
		PastDuration: &objects.APIKeyQuotaPastDuration{
			Value: 5,
			Unit:  objects.APIKeyQuotaPastDurationUnitMinute,
		},
	}, time.UTC)
	require.NoError(t, err)
	require.NotNil(t, window.Start)
	require.NotNil(t, window.End)
	require.Equal(t, now.Add(-5*time.Minute), *window.Start)
	require.Equal(t, now, *window.End)
	require.True(t, window.EndInclusive)
}

func TestQuotaWindow_AllTime(t *testing.T) {
	now := time.Date(2026, 1, 20, 1, 2, 3, 0, time.UTC)
	window, err := quotaWindow(now, objects.APIKeyQuotaPeriod{
		Type: objects.APIKeyQuotaPeriodTypeAllTime,
	}, time.UTC)
	require.NoError(t, err)
	require.Nil(t, window.Start)
	require.NotNil(t, window.End)
	require.Equal(t, now, *window.End)
	require.True(t, window.EndInclusive)
}

func TestQuotaWindow_CalendarDay_Timezone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	now := time.Date(2026, 1, 20, 1, 2, 3, 0, time.UTC)
	window, err := quotaWindow(now, objects.APIKeyQuotaPeriod{
		Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
		CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
			Unit: objects.APIKeyQuotaCalendarDurationUnitDay,
		},
	}, loc)
	require.NoError(t, err)
	require.NotNil(t, window.Start)
	require.NotNil(t, window.End)

	require.Equal(t, time.Date(2026, 1, 19, 16, 0, 0, 0, time.UTC), *window.Start)
	require.Equal(t, time.Date(2026, 1, 20, 16, 0, 0, 0, time.UTC), *window.End)
	require.False(t, window.EndInclusive)
}

func TestQuotaWindow_CalendarMonth_Timezone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	now := time.Date(2026, 1, 20, 1, 2, 3, 0, time.UTC)
	window, err := quotaWindow(now, objects.APIKeyQuotaPeriod{
		Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
		CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
			Unit: objects.APIKeyQuotaCalendarDurationUnitMonth,
		},
	}, loc)
	require.NoError(t, err)
	require.NotNil(t, window.Start)
	require.NotNil(t, window.End)

	require.Equal(t, time.Date(2025, 12, 31, 16, 0, 0, 0, time.UTC), *window.Start)
	require.Equal(t, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), *window.End)
	require.False(t, window.EndInclusive)
}

func TestQuotaService_CalendarDuration_ExcludesUsageAtWindowEnd(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	p, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	windowEnd := time.Date(2026, 1, 21, 0, 0, 0, 0, time.UTC)
	apiKeyID := 12

	req, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(windowEnd).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(req.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetTotalTokens(10).
		SetTotalCost(1.0).
		SetCreatedAt(windowEnd).
		Save(ctx)
	require.NoError(t, err)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)
	window := QuotaWindow{
		Start: lo.ToPtr(windowEnd.Add(-24 * time.Hour)),
		End:   lo.ToPtr(windowEnd),
	}

	count, err := svc.requestCount(ctx, quotaScope{apiKeyID: apiKeyID}, window)
	require.NoError(t, err)
	require.Equal(t, int64(0), count)

	usage, err := svc.usageAgg(ctx, quotaScope{apiKeyID: apiKeyID}, window, true, true)
	require.NoError(t, err)
	require.Equal(t, int64(0), usage.TotalTokens)
	require.True(t, usage.TotalCost.Equal(decimal.Zero))
}

func TestQuotaService_CalendarDay_CostExceeded(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	p, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	now := time.Now().UTC()
	apiKeyID := 3

	req, err := client.Request.Create().
		SetProjectID(p.ID).
		SetAPIKeyID(apiKeyID).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SetCreatedAt(now).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(req.ID).
		SetAPIKeyID(apiKeyID).
		SetProjectID(p.ID).
		SetChannelID(1).
		SetModelID("m").
		SetSource(usagelog.SourceAPI).
		SetFormat("openai/chat_completions").
		SetPromptTokens(1).
		SetCompletionTokens(1).
		SetTotalTokens(2).
		SetTotalCost(11.0).
		SetCreatedAt(now).
		Save(ctx)
	require.NoError(t, err)

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	svc := NewQuotaService(client, systemService, nil)
	quota := &objects.APIKeyQuota{
		Cost: lo.ToPtr(decimal.NewFromFloat(10.0)),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
			CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
				Unit: objects.APIKeyQuotaCalendarDurationUnitDay,
			},
		},
	}

	res, err := svc.CheckAPIKeyQuota(ctx, apiKeyID, quota)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "cost quota exceeded")
}
