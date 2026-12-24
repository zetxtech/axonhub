package gql

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestAnalyticsDimensionStatsByProject(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:analytics-project-dimension?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	resolver := &queryResolver{&Resolver{
		client:        client,
		systemService: biz.NewSystemService(biz.SystemServiceParams{Ent: client}),
	}}

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("Project channel").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"project-model"}).
		SetDefaultTestModel("project-model").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	alpha, err := client.Project.Create().SetName("Alpha").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)

	beta, err := client.Project.Create().SetName("Beta").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)

	removed, err := client.Project.Create().SetName("Removed").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)

	now := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)

	createUsage := func(projectID, apiKeyID int, totalTokens int64, cost float64) {
		_, createErr := client.UsageLog.Create().
			SetRequestID(0).
			SetProjectID(projectID).
			SetAPIKeyID(apiKeyID).
			SetChannelID(ch.ID).
			SetModelID("project-model").
			SetPromptTokens(totalTokens / 2).
			SetCompletionTokens(totalTokens - totalTokens/2).
			SetTotalTokens(totalTokens).
			SetTotalCost(cost).
			SetCreatedAt(now).
			Save(ctx)
		require.NoError(t, createErr)
	}

	// Two keys in project Alpha, one key in project Beta and one log of a removed project.
	createUsage(alpha.ID, 1, 100, 1.5)
	createUsage(alpha.ID, 2, 50, 0.5)
	createUsage(beta.ID, 3, 400, 4.0)
	createUsage(removed.ID, 4, 999, 9.0)

	// Soft-deleted projects keep historical usage logs but are not part of the breakdown.
	_, err = client.Project.UpdateOneID(removed.ID).SetDeletedAt(int(now.Unix())).Save(ctx)
	require.NoError(t, err)

	stats, err := resolver.AnalyticsDimensionStats(ctx, nil, "project")
	require.NoError(t, err)
	require.Len(t, stats, 2)

	// Ordered by total tokens descending.
	require.Equal(t, "Beta", stats[0].Name)
	require.Equal(t, fmt.Sprintf("%d", beta.ID), stats[0].ID)
	require.Equal(t, 1, stats[0].RequestCount)
	require.Equal(t, 400, stats[0].TotalTokens)
	require.InDelta(t, 4.0, stats[0].Cost, 1e-9)

	require.Equal(t, "Alpha", stats[1].Name)
	require.Equal(t, fmt.Sprintf("%d", alpha.ID), stats[1].ID)
	require.Equal(t, 2, stats[1].RequestCount)
	require.Equal(t, 150, stats[1].TotalTokens)
	require.InDelta(t, 2.0, stats[1].Cost, 1e-9)

	// The project filter narrows the breakdown to the selected project.
	filtered, err := resolver.AnalyticsDimensionStats(ctx, &AnalyticsFilter{
		ProjectIDs: []*objects.GUID{{Type: ent.TypeProject, ID: alpha.ID}},
	}, "project")
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	require.Equal(t, "Alpha", filtered[0].Name)

	// Unsupported dimensions still list every supported one, including project.
	_, err = resolver.AnalyticsDimensionStats(ctx, nil, "unknown")
	require.Error(t, err)
	require.Contains(t, err.Error(), "project")
}
