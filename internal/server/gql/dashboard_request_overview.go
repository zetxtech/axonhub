package gql

import (
	"context"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/pkg/xtime"
)

func dashboardRequestPeriods(window string, loc *time.Location) (current, previous *xtime.Period) {
	periods := xtime.GetCalendarPeriods(loc)
	switch window {
	case "day":
		current = &periods.Today
		previous = &xtime.Period{Start: current.Start.In(loc).AddDate(0, 0, -1).UTC(), End: current.Start}
	case "week":
		current = &periods.ThisWeek
		previous = &periods.LastWeek
	case "month":
		current = &periods.ThisMonth
		previous = &xtime.Period{Start: current.Start.In(loc).AddDate(0, -1, 0).UTC(), End: current.Start}
	}
	return current, previous
}

// queryDashboardRequestOverview counts request records, not usage logs, so
// failed requests remain in the total for every selected period.
func (r *queryResolver) queryDashboardRequestOverview(ctx context.Context, current, previous *xtime.Period) (*DashboardRequestOverview, error) {
	query := r.client.Request.Query()
	if current != nil {
		query.Where(request.CreatedAtGTE(current.Start), request.CreatedAtLT(current.End))
	}
	var rows []struct {
		Status request.Status `json:"status"`
		Count  int            `json:"count"`
	}
	if err := query.GroupBy(request.FieldStatus).Aggregate(ent.Count()).Scan(ctx, &rows); err != nil {
		return nil, fmt.Errorf("failed to count requests by status: %w", err)
	}

	stats := &DashboardRequestOverview{}
	for _, row := range rows {
		stats.TotalRequests += row.Count
		switch row.Status {
		case request.StatusCompleted:
			stats.CompletedRequests = row.Count
		case request.StatusFailed:
			stats.FailedRequests = row.Count
		}
	}
	if previous != nil {
		n, err := r.client.Request.Query().
			Where(request.CreatedAtGTE(previous.Start), request.CreatedAtLT(previous.End)).
			Count(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to count previous period requests: %w", err)
		}
		stats.PreviousPeriodRequests = &n
	}
	return stats, nil
}
