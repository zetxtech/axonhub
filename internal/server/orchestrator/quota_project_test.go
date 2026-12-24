package orchestrator

import (
	"context"
	"net/http"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

func TestEnforceQuotaEnforcesProjectQuota(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	projects := biz.NewProjectService(biz.ProjectServiceParams{
		CacheConfig: cacheConfig,
		Ent:         client,
		UserCache:   biz.NewUserCache(cacheConfig),
	})
	systemService := biz.NewSystemService(biz.SystemServiceParams{CacheConfig: cacheConfig, Ent: client})
	quotaService := biz.NewQuotaService(client, systemService, projects)

	projectRow, err := client.Project.Create().
		SetName("p").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	cost := decimal.RequireFromString("1.0")
	_, err = projects.UpdateProjectQuota(ctx, projectRow.ID, &objects.APIKeyQuota{
		Cost:   &cost,
		Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime},
	})
	require.NoError(t, err)

	reqRow, err := client.Request.Create().
		SetProjectID(projectRow.ID).
		SetAPIKeyID(7).
		SetModelID("m").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(reqRow.ID).
		SetAPIKeyID(7).
		SetProjectID(projectRow.ID).
		SetChannelID(1).
		SetModelID("m").
		SetTotalCost(5).
		Save(ctx)
	require.NoError(t, err)

	state := &PersistenceState{APIKey: &ent.APIKey{ID: 7, ProjectID: projectRow.ID}}
	inbound := &PersistentInboundTransformer{state: state}
	middleware := enforceQuota(inbound, quotaService)

	_, err = middleware.OnInboundLlmRequest(ctx, &llm.Request{Model: "m"})

	var responseErr *llm.ResponseError
	require.ErrorAs(t, err, &responseErr)
	require.Equal(t, http.StatusForbidden, responseErr.StatusCode)
	require.Equal(t, "quota_exceeded", responseErr.Detail.Code)
	require.Contains(t, responseErr.Detail.Message, "cost quota exceeded")

	// Clearing the project quota lets the request through again.
	_, err = projects.UpdateProjectQuota(ctx, projectRow.ID, nil)
	require.NoError(t, err)

	_, err = middleware.OnInboundLlmRequest(ctx, &llm.Request{Model: "m"})
	require.NoError(t, err)

	// A request of another project is not charged to this project's usage.
	otherProject, err := client.Project.Create().
		SetName("other").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	_, err = projects.UpdateProjectQuota(ctx, projectRow.ID, &objects.APIKeyQuota{
		Cost:   &cost,
		Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime},
	})
	require.NoError(t, err)

	otherState := &PersistenceState{APIKey: &ent.APIKey{ID: 8, ProjectID: otherProject.ID}}
	otherMiddleware := enforceQuota(&PersistentInboundTransformer{state: otherState}, quotaService)

	_, err = otherMiddleware.OnInboundLlmRequest(ctx, &llm.Request{Model: "m"})
	require.NoError(t, err)
}
