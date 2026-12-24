// 职责: 验证配额预占会计入检查、请求终态后不再占用。
// 关联文件:
//
//	internal/server/biz/quota.go

package biz

import (
	"context"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestQuotaReservationCountsAgainstCostQuota(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	systemService := NewSystemService(SystemServiceParams{CacheConfig: xcache.Config{}, Ent: client})
	quotaService := NewQuotaService(client, systemService, nil)

	task, err := client.Request.Create().
		SetProjectID(1).
		SetModelID("video-model").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(ctx)
	require.NoError(t, err)

	quota := &objects.APIKeyQuota{Cost: decimalPtr("1.0"), Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}

	result, err := quotaService.CheckAPIKeyQuotaWithExtra(ctx, 7, quota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.True(t, result.Allowed)

	require.NoError(t, quotaService.ReserveQuota(ctx, ReserveQuotaParams{
		APIKeyID: 7, RequestID: task.ID, Cost: decimal.RequireFromString("0.6"), TTL: MaxQuotaReservationTTL,
	}))

	// An in-flight request also counts against a requests quota.
	requestsQuota := &objects.APIKeyQuota{Requests: lo.ToPtr(int64(1)), Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}

	result, err = quotaService.CheckAPIKeyQuota(ctx, 7, requestsQuota)
	require.NoError(t, err)
	require.False(t, result.Allowed)

	result, err = quotaService.CheckAPIKeyQuota(ctx, 8, requestsQuota)
	require.NoError(t, err)
	require.True(t, result.Allowed)

	// The held reservation counts, so another equal estimate no longer fits.
	result, err = quotaService.CheckAPIKeyQuotaWithExtra(ctx, 7, quota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.False(t, result.Allowed)

	// A different key is unaffected.
	result, err = quotaService.CheckAPIKeyQuotaWithExtra(ctx, 8, quota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.True(t, result.Allowed)

	// A failed request stops holding quota.
	_, err = client.Request.UpdateOneID(task.ID).SetStatus(request.StatusFailed).Save(ctx)
	require.NoError(t, err)

	result, err = quotaService.CheckAPIKeyQuotaWithExtra(ctx, 7, quota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.True(t, result.Allowed)

	result, err = quotaService.CheckAPIKeyQuota(ctx, 7, requestsQuota)
	require.NoError(t, err)
	require.True(t, result.Allowed, "a failed request must not hold a request slot")

	// Reserving is idempotent per request.
	require.NoError(t, quotaService.ReserveQuota(ctx, ReserveQuotaParams{
		APIKeyID: 7, RequestID: task.ID, Cost: decimal.RequireFromString("0.2"), TTL: MaxQuotaReservationTTL,
	}))
	require.NoError(t, quotaService.ReserveQuota(ctx, ReserveQuotaParams{
		APIKeyID: 7, RequestID: task.ID, Cost: decimal.RequireFromString("0.3"), TTL: MaxQuotaReservationTTL,
	}))

	reservations, err := client.QuotaReservation.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, reservations, 1)
	require.InDelta(t, 0.3, reservations[0].Cost, 1e-9)

	require.NoError(t, quotaService.ReleaseQuota(ctx, task.ID))

	reservations, err = client.QuotaReservation.Query().All(ctx)
	require.NoError(t, err)
	require.Empty(t, reservations)
}

func TestQuotaReservationCountsAgainstProjectQuota(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	systemService := NewSystemService(SystemServiceParams{CacheConfig: xcache.Config{}, Ent: client})
	quotaService := NewQuotaService(client, systemService, nil)

	task, err := client.Request.Create().
		SetProjectID(9).
		SetModelID("video-model").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(ctx)
	require.NoError(t, err)

	projectQuota := &objects.APIKeyQuota{Cost: decimalPtr("1.0"), Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}

	// A reservation that belongs to the project occupies the project quota.
	require.NoError(t, quotaService.ReserveQuota(ctx, ReserveQuotaParams{
		APIKeyID: 7, ProjectID: 9, RequestID: task.ID, Cost: decimal.RequireFromString("0.6"), TTL: MaxQuotaReservationTTL,
	}))

	result, err := quotaService.CheckProjectQuota(ctx, 9, projectQuota)
	require.NoError(t, err)
	require.True(t, result.Allowed)

	// The held reservation counts, so another equal estimate no longer fits.
	result, err = quotaService.CheckProjectQuotaWithExtra(ctx, 9, projectQuota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.False(t, result.Allowed)

	// Another project is unaffected.
	result, err = quotaService.CheckProjectQuotaWithExtra(ctx, 10, projectQuota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.True(t, result.Allowed)

	// An in-flight request also occupies a project request slot.
	requestsQuota := &objects.APIKeyQuota{Requests: lo.ToPtr(int64(1)), Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}

	result, err = quotaService.CheckProjectQuota(ctx, 9, requestsQuota)
	require.NoError(t, err)
	require.False(t, result.Allowed)

	// A failed request stops holding project quota.
	_, err = client.Request.UpdateOneID(task.ID).SetStatus(request.StatusFailed).Save(ctx)
	require.NoError(t, err)

	result, err = quotaService.CheckProjectQuotaWithExtra(ctx, 9, projectQuota, decimal.RequireFromString("0.6"))
	require.NoError(t, err)
	require.True(t, result.Allowed)

	// Re-reserving keeps a single row holding both scopes.
	require.NoError(t, quotaService.ReserveQuota(ctx, ReserveQuotaParams{
		APIKeyID: 7, ProjectID: 9, RequestID: task.ID, Cost: decimal.RequireFromString("0.3"), TTL: MaxQuotaReservationTTL,
	}))

	reservations, err := client.QuotaReservation.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, reservations, 1)
	require.NotNil(t, reservations[0].ProjectID)
	require.Equal(t, 9, *reservations[0].ProjectID)

	require.NoError(t, quotaService.ReleaseQuota(ctx, task.ID))
}

func decimalPtr(value string) *decimal.Decimal {
	parsed := decimal.RequireFromString(value)

	return &parsed
}
