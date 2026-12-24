package biz

import (
	"context"
	"fmt"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/shopspring/decimal"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/quotareservation"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xtime"
)

type QuotaWindow struct {
	Start        *time.Time
	End          *time.Time
	EndInclusive bool
}

type QuotaUsage struct {
	RequestCount int64
	TotalTokens  int64
	TotalCost    decimal.Decimal
}

type QuotaCheckResult struct {
	Allowed bool
	Message string
	Window  QuotaWindow
}

type QuotaResult struct {
	Window QuotaWindow
	Usage  QuotaUsage
}

type QuotaService struct {
	ent      *ent.Client
	system   *SystemService
	projects *ProjectService
}

func NewQuotaService(entClient *ent.Client, systemService *SystemService, projectService *ProjectService) *QuotaService {
	return &QuotaService{ent: entClient, system: systemService, projects: projectService}
}

// quotaScope identifies the account a quota belongs to. A request is charged to
// the API key profile that accepted it, to the project that owns the key, or to
// both, so a scope carries either id and reservations aggregate per scope.
type quotaScope struct {
	apiKeyID  int
	projectID int
}

func (s quotaScope) filterUsageLog(q *ent.UsageLogQuery) (*ent.UsageLogQuery, error) {
	switch {
	case s.apiKeyID != 0:
		return q.Where(usagelog.APIKeyIDEQ(s.apiKeyID)), nil
	case s.projectID != 0:
		return q.Where(usagelog.ProjectIDEQ(s.projectID)), nil
	default:
		return nil, fmt.Errorf("quota scope has no account")
	}
}

func (s quotaScope) filterReservations(q *ent.QuotaReservationQuery) (*ent.QuotaReservationQuery, error) {
	switch {
	case s.apiKeyID != 0:
		return q.Where(quotareservation.APIKeyIDEQ(s.apiKeyID)), nil
	case s.projectID != 0:
		return q.Where(quotareservation.ProjectIDEQ(s.projectID)), nil
	default:
		return nil, fmt.Errorf("quota scope has no account")
	}
}

func (s *QuotaService) CheckAPIKeyQuota(ctx context.Context, apiKeyID int, quota *objects.APIKeyQuota) (QuotaCheckResult, error) {
	return s.checkQuotaWithExtra(ctx, quotaScope{apiKeyID: apiKeyID}, quota, decimal.Zero)
}

// CheckAPIKeyQuotaWithExtra checks the quota while charging an additional
// estimated cost that is not yet part of the recorded usage or the active
// reservations. Callers use it to verify that a request about to be accepted
// still fits the quota.
func (s *QuotaService) CheckAPIKeyQuotaWithExtra(
	ctx context.Context,
	apiKeyID int,
	quota *objects.APIKeyQuota,
	extra decimal.Decimal,
) (QuotaCheckResult, error) {
	return s.checkQuotaWithExtra(ctx, quotaScope{apiKeyID: apiKeyID}, quota, extra)
}

// CheckProjectQuota checks the quota of a project without an extra estimate.
func (s *QuotaService) CheckProjectQuota(ctx context.Context, projectID int, quota *objects.APIKeyQuota) (QuotaCheckResult, error) {
	return s.checkQuotaWithExtra(ctx, quotaScope{projectID: projectID}, quota, decimal.Zero)
}

// CheckProjectQuotaWithExtra checks the project quota while charging an
// additional estimated cost, mirroring CheckAPIKeyQuotaWithExtra.
func (s *QuotaService) CheckProjectQuotaWithExtra(
	ctx context.Context,
	projectID int,
	quota *objects.APIKeyQuota,
	extra decimal.Decimal,
) (QuotaCheckResult, error) {
	return s.checkQuotaWithExtra(ctx, quotaScope{projectID: projectID}, quota, extra)
}

// ProjectQuota returns the configured quota of a project, or nil when the
// project has none. The read goes through the shared project cache.
func (s *QuotaService) ProjectQuota(ctx context.Context, projectID int) (*objects.APIKeyQuota, error) {
	if s.projects == nil || projectID == 0 {
		return nil, nil
	}

	var project *ent.Project

	project, err := authz.RunWithSystemBypass(ctx, "quota-project", func(bypassCtx context.Context) (*ent.Project, error) {
		return s.projects.GetProjectByID(bypassCtx, projectID)
	})
	if err != nil {
		return nil, err
	}

	return project.Quota, nil
}

func (s *QuotaService) checkQuotaWithExtra(
	ctx context.Context,
	scope quotaScope,
	quota *objects.APIKeyQuota,
	extra decimal.Decimal,
) (QuotaCheckResult, error) {
	if quota == nil {
		return QuotaCheckResult{Allowed: true}, nil
	}

	loc := s.system.TimeLocation(ctx)

	window, err := quotaWindow(xtime.UTCNow(), quota.Period, loc)
	if err != nil {
		return QuotaCheckResult{}, err
	}

	var reqCount int64

	if quota.Requests != nil {
		count, err := authz.RunWithSystemBypass(ctx, "quota-request-count", func(bypassCtx context.Context) (int64, error) {
			return s.requestCount(bypassCtx, scope, window)
		})
		if err != nil {
			return QuotaCheckResult{}, err
		}

		reqCount = count
	}

	if quota.TotalTokens == nil && quota.Cost == nil && quota.Requests == nil {
		return QuotaCheckResult{
			Allowed: true,
			Window:  window,
		}, nil
	}

	var usageAgg usageAggResult

	if quota.TotalTokens != nil || quota.Cost != nil {
		aggs, err := authz.RunWithSystemBypass(ctx, "quota-usage-agg", func(bypassCtx context.Context) (usageAggResult, error) {
			return s.usageAgg(bypassCtx, scope, window, quota.TotalTokens != nil, quota.Cost != nil)
		})
		if err != nil {
			return QuotaCheckResult{}, err
		}

		usageAgg = aggs
	}

	if quota.TotalTokens != nil && usageAgg.TotalTokens >= *quota.TotalTokens {
		return QuotaCheckResult{
			Allowed: false,
			Message: fmt.Sprintf("total_tokens quota exceeded: %d/%d", usageAgg.TotalTokens, *quota.TotalTokens),
			Window:  window,
		}, nil
	}

	if quota.Requests != nil || quota.Cost != nil {
		reservations, err := authz.RunWithSystemBypass(ctx, "quota-active-reservations", func(bypassCtx context.Context) (reservationAgg, error) {
			return s.activeReservations(bypassCtx, scope, window)
		})
		if err != nil {
			return QuotaCheckResult{}, err
		}

		if quota.Requests != nil {
			// In-flight requests are counted as requests too, so a burst of
			// asynchronous tasks cannot exceed the quota before their usage lands.
			chargedRequests := reqCount + reservations.Count
			if chargedRequests >= *quota.Requests {
				return QuotaCheckResult{
					Allowed: false,
					Message: fmt.Sprintf("requests quota exceeded: %d/%d", chargedRequests, *quota.Requests),
					Window:  window,
				}, nil
			}
		}

		if quota.Cost != nil {
			charged := usageAgg.TotalCost.Add(reservations.Cost).Add(extra)
			if charged.GreaterThanOrEqual(*quota.Cost) {
				return QuotaCheckResult{
					Allowed: false,
					Message: fmt.Sprintf("cost quota exceeded: %s/%s", charged.String(), quota.Cost.String()),
					Window:  window,
				}, nil
			}
		}
	}

	return QuotaCheckResult{
		Allowed: true,
		Window:  window,
	}, nil
}

// ReserveQuotaParams describes the estimated cost held for one request.
type ReserveQuotaParams struct {
	APIKeyID int
	// ProjectID optionally charges the same reservation against the project
	// quota as well, so the in-flight cost occupies both scopes.
	ProjectID   int
	RequestID   int
	Cost        decimal.Decimal
	ModelID     string
	ReferenceID string
	TTL         time.Duration
}

// MaxQuotaReservationTTL bounds how long an unreleased reservation keeps
// counting against a key. Asynchronous video tasks settle well before it.
const MaxQuotaReservationTTL = 24 * time.Hour

// reservationAgg is the aggregate of active reservations covering one key
// window: how many requests are in flight and the cost they hold.
type reservationAgg struct {
	Count int64
	Cost  decimal.Decimal
}

// activeReservations aggregates the unexpired reservations charged against the
// scope within the quota window. A reservation stops counting as soon as its
// request reached a terminal state: a written usage log replaces it, and a
// failed or canceled request is never charged. The periodic purge then cleans
// the rows up.
func (s *QuotaService) activeReservations(ctx context.Context, scope quotaScope, window QuotaWindow) (reservationAgg, error) {
	q, err := scope.filterReservations(s.ent.QuotaReservation.Query().Where(
		quotareservation.ExpiresAtGT(xtime.UTCNow()),
		quotareservation.Not(quotareservation.HasRequestWith(
			request.Or(
				request.HasUsageLogs(),
				request.StatusIn(request.StatusFailed, request.StatusCanceled),
			),
		)),
	))
	if err != nil {
		return reservationAgg{}, err
	}

	if window.Start != nil {
		q = q.Where(quotareservation.CreatedAtGTE(*window.Start))
	}

	if window.End != nil {
		if window.EndInclusive {
			q = q.Where(quotareservation.CreatedAtLTE(*window.End))
		} else {
			q = q.Where(quotareservation.CreatedAtLT(*window.End))
		}
	}

	type row struct {
		Count     int64   `json:"count"`
		TotalCost float64 `json:"total_cost"`
	}

	var rows []row

	err = q.Modify(func(sel *sql.Selector) {
		sel.Select(
			sql.As("COUNT(*)", "count"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(quotareservation.FieldCost)), "total_cost"),
		)
	}).Scan(ctx, &rows)
	if err != nil {
		return reservationAgg{}, err
	}

	if len(rows) == 0 {
		return reservationAgg{}, nil
	}

	return reservationAgg{Count: rows[0].Count, Cost: decimal.NewFromFloat(rows[0].TotalCost)}, nil
}

// ReserveQuota records the estimated cost held for a request. Reserving is
// idempotent per request: a retry or a channel switch replaces the previous
// amount instead of stacking. The caller is expected to have verified the
// estimate with CheckAPIKeyQuotaWithExtra first.
func (s *QuotaService) ReserveQuota(ctx context.Context, params ReserveQuotaParams) error {
	if params.Cost.LessThanOrEqual(decimal.Zero) {
		return nil
	}

	ttl := params.TTL
	if ttl <= 0 || ttl > MaxQuotaReservationTTL {
		ttl = MaxQuotaReservationTTL
	}

	expiresAt := xtime.UTCNow().Add(ttl)
	cost := params.Cost.InexactFloat64()

	mut := s.ent.QuotaReservation.Update().Where(quotareservation.RequestIDEQ(params.RequestID)).
		SetCost(cost).
		SetExpiresAt(expiresAt).
		SetModelID(params.ModelID).
		SetReferenceID(params.ReferenceID)

	updated, err := mut.Save(ctx)
	if err != nil {
		return err
	}

	if updated > 0 {
		return nil
	}

	create := s.ent.QuotaReservation.Create().
		SetAPIKeyID(params.APIKeyID).
		SetRequestID(params.RequestID).
		SetCost(cost).
		SetExpiresAt(expiresAt).
		SetModelID(params.ModelID).
		SetReferenceID(params.ReferenceID)

	if params.ProjectID != 0 {
		create = create.SetProjectID(params.ProjectID)
	}

	_, err = create.Save(ctx)

	return err
}

// ReleaseQuota removes the reservation held by a finished request.
func (s *QuotaService) ReleaseQuota(ctx context.Context, requestID int) error {
	_, err := s.ent.QuotaReservation.Delete().Where(quotareservation.RequestIDEQ(requestID)).Exec(ctx)
	return err
}

// PurgeExpiredQuotaReservations deletes reservations that can no longer apply.
func (s *QuotaService) PurgeExpiredQuotaReservations(ctx context.Context) (int, error) {
	return s.ent.QuotaReservation.Delete().Where(quotareservation.ExpiresAtLTE(xtime.UTCNow())).Exec(ctx)
}

// ProfileQuotaUsage is the per-profile quota usage of an API key, shared by the
// admin and OpenAPI GraphQL resolvers so the "iterate profiles → GetQuota" logic
// lives in one place.
type ProfileQuotaUsage struct {
	ProfileName string
	Quota       *objects.APIKeyQuota
	Window      QuotaWindow
	Usage       QuotaUsage
}

// ProfileQuotaUsages returns the realtime quota usage for every profile on the
// given API key that has a quota configured. The caller is responsible for
// loading the key (and thereby applying authorization); this method only reads
// usage aggregates for the key's id.
func (s *QuotaService) ProfileQuotaUsages(ctx context.Context, apiKey *ent.APIKey) ([]ProfileQuotaUsage, error) {
	if apiKey.Profiles == nil || len(apiKey.Profiles.Profiles) == 0 {
		return nil, nil
	}

	out := make([]ProfileQuotaUsage, 0, len(apiKey.Profiles.Profiles))

	for _, p := range apiKey.Profiles.Profiles {
		if p.Quota == nil {
			continue
		}

		res, err := s.GetQuota(ctx, apiKey.ID, p.Quota)
		if err != nil {
			return nil, err
		}

		out = append(out, ProfileQuotaUsage{
			ProfileName: p.Name,
			Quota:       p.Quota,
			Window:      res.Window,
			Usage:       res.Usage,
		})
	}

	return out, nil
}

func (s *QuotaService) GetQuota(ctx context.Context, apiKeyID int, quota *objects.APIKeyQuota) (QuotaResult, error) {
	return s.getQuota(ctx, quotaScope{apiKeyID: apiKeyID}, quota)
}

// GetProjectQuota returns the recorded usage of a project against its quota,
// used by the admin UI to show the current consumption.
func (s *QuotaService) GetProjectQuota(ctx context.Context, projectID int, quota *objects.APIKeyQuota) (QuotaResult, error) {
	return s.getQuota(ctx, quotaScope{projectID: projectID}, quota)
}

func (s *QuotaService) getQuota(ctx context.Context, scope quotaScope, quota *objects.APIKeyQuota) (QuotaResult, error) {
	if quota == nil {
		return QuotaResult{}, nil
	}

	loc := s.system.TimeLocation(ctx)

	window, err := quotaWindow(xtime.UTCNow(), quota.Period, loc)
	if err != nil {
		return QuotaResult{}, err
	}

	// The caller authorized access to the key; the usage aggregates are host reads.
	reqCount, err := authz.RunAsHost(ctx, s.ent, "quota-request-count", func(hostCtx context.Context) (int64, error) {
		return s.requestCount(hostCtx, scope, window)
	})
	if err != nil {
		return QuotaResult{}, err
	}

	usageAgg, err := authz.RunAsHost(ctx, s.ent, "quota-usage-agg", func(hostCtx context.Context) (usageAggResult, error) {
		return s.usageAgg(hostCtx, scope, window, true, true)
	})
	if err != nil {
		return QuotaResult{}, err
	}

	return QuotaResult{
		Window: window,
		Usage: QuotaUsage{
			RequestCount: reqCount,
			TotalTokens:  usageAgg.TotalTokens,
			TotalCost:    usageAgg.TotalCost,
		},
	}, nil
}

func quotaWindow(now time.Time, period objects.APIKeyQuotaPeriod, loc *time.Location) (QuotaWindow, error) {
	if loc == nil {
		loc = time.UTC
	}

	switch period.Type {
	case objects.APIKeyQuotaPeriodTypeAllTime:
		end := now
		return QuotaWindow{End: &end, EndInclusive: true}, nil
	case objects.APIKeyQuotaPeriodTypePastDuration:
		if period.PastDuration == nil {
			return QuotaWindow{}, fmt.Errorf("pastDuration is required")
		}

		if period.PastDuration.Value <= 0 {
			return QuotaWindow{}, fmt.Errorf("pastDuration.value must be positive")
		}

		var d time.Duration

		switch period.PastDuration.Unit {
		case objects.APIKeyQuotaPastDurationUnitMinute:
			d = time.Duration(period.PastDuration.Value) * time.Minute
		case objects.APIKeyQuotaPastDurationUnitHour:
			d = time.Duration(period.PastDuration.Value) * time.Hour
		case objects.APIKeyQuotaPastDurationUnitDay:
			d = time.Duration(period.PastDuration.Value) * 24 * time.Hour
		default:
			return QuotaWindow{}, fmt.Errorf("unknown pastDuration.unit: %s", period.PastDuration.Unit)
		}

		start := now.Add(-d)
		end := now

		return QuotaWindow{Start: &start, End: &end, EndInclusive: true}, nil
	case objects.APIKeyQuotaPeriodTypeCalendarDuration:
		if period.CalendarDuration == nil {
			return QuotaWindow{}, fmt.Errorf("calendarDuration is required")
		}

		switch period.CalendarDuration.Unit {
		case objects.APIKeyQuotaCalendarDurationUnitDay:
			nowLocal := now.In(loc)
			startLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
			endLocal := startLocal.AddDate(0, 0, 1)
			start := startLocal.UTC()
			end := endLocal.UTC()

			return QuotaWindow{Start: &start, End: &end}, nil
		case objects.APIKeyQuotaCalendarDurationUnitMonth:
			nowLocal := now.In(loc)
			startLocal := time.Date(nowLocal.Year(), nowLocal.Month(), 1, 0, 0, 0, 0, loc)
			endLocal := startLocal.AddDate(0, 1, 0)
			start := startLocal.UTC()
			end := endLocal.UTC()

			return QuotaWindow{Start: &start, End: &end}, nil
		default:
			return QuotaWindow{}, fmt.Errorf("unknown calendarDuration.unit: %s", period.CalendarDuration.Unit)
		}
	default:
		return QuotaWindow{}, fmt.Errorf("unknown period.type: %s", period.Type)
	}
}

func (s *QuotaService) requestCount(ctx context.Context, scope quotaScope, window QuotaWindow) (int64, error) {
	q, err := scope.filterUsageLog(s.ent.UsageLog.Query())
	if err != nil {
		return 0, err
	}

	if window.Start != nil {
		q = q.Where(usagelog.CreatedAtGTE(*window.Start))
	}

	if window.End != nil {
		if window.EndInclusive {
			q = q.Where(usagelog.CreatedAtLTE(*window.End))
		} else {
			q = q.Where(usagelog.CreatedAtLT(*window.End))
		}
	}

	n, err := q.Count(ctx)
	if err != nil {
		return 0, err
	}

	return int64(n), nil
}

type usageAggResult struct {
	TotalTokens int64
	TotalCost   decimal.Decimal
}

func (s *QuotaService) usageAgg(ctx context.Context, scope quotaScope, window QuotaWindow, needTokens bool, needCost bool) (usageAggResult, error) {
	if !needTokens && !needCost {
		return usageAggResult{}, nil
	}

	queryAgg := func(q *ent.UsageLogQuery) (usageAggResult, error) {
		if window.Start != nil {
			q = q.Where(usagelog.CreatedAtGTE(*window.Start))
		}

		if window.End != nil {
			if window.EndInclusive {
				q = q.Where(usagelog.CreatedAtLTE(*window.End))
			} else {
				q = q.Where(usagelog.CreatedAtLT(*window.End))
			}
		}

		switch {
		case needTokens && needCost:
			type row struct {
				TotalTokens int64   `json:"total_tokens"`
				TotalCost   float64 `json:"total_cost"`
			}

			var rows []row

			err := q.Modify(func(s *sql.Selector) {
				s.Select(
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalTokens)), "total_tokens"),
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalCost)), "total_cost"),
				)
			}).Scan(ctx, &rows)
			if err != nil {
				return usageAggResult{}, err
			}

			if len(rows) == 0 {
				return usageAggResult{TotalCost: decimal.Zero}, nil
			}

			return usageAggResult{
				TotalTokens: rows[0].TotalTokens,
				TotalCost:   decimal.NewFromFloat(rows[0].TotalCost),
			}, nil
		case needTokens:
			type row struct {
				TotalTokens int64 `json:"total_tokens"`
			}

			var rows []row

			err := q.Modify(func(s *sql.Selector) {
				s.Select(
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalTokens)), "total_tokens"),
				)
			}).Scan(ctx, &rows)
			if err != nil {
				return usageAggResult{}, err
			}

			if len(rows) == 0 {
				return usageAggResult{TotalCost: decimal.Zero}, nil
			}

			return usageAggResult{TotalTokens: rows[0].TotalTokens, TotalCost: decimal.Zero}, nil
		default:
			type row struct {
				TotalCost float64 `json:"total_cost"`
			}

			var rows []row

			err := q.Modify(func(s *sql.Selector) {
				s.Select(
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalCost)), "total_cost"),
				)
			}).Scan(ctx, &rows)
			if err != nil {
				return usageAggResult{}, err
			}

			if len(rows) == 0 {
				return usageAggResult{TotalCost: decimal.Zero}, nil
			}

			return usageAggResult{TotalCost: decimal.NewFromFloat(rows[0].TotalCost)}, nil
		}
	}

	base, err := scope.filterUsageLog(s.ent.UsageLog.Query())
	if err != nil {
		return usageAggResult{}, err
	}

	agg1, err := queryAgg(base)
	if err != nil {
		return usageAggResult{}, err
	}

	//  Compatible with old usage log without api_key_id.
	//  DO NOT NEED FOR NOW.
	// agg2, err := queryAgg(s.ent.UsageLog.Query().Where(
	// 	usagelog.APIKeyIDIsNil(),
	// 	usagelog.HasRequestWith(request.APIKeyIDEQ(apiKeyID)),
	// ))
	// if err != nil {
	// 	return usageAggResult{}, err
	// }

	return usageAggResult{
		TotalTokens: agg1.TotalTokens, // + agg2.TotalTokens,
		TotalCost:   agg1.TotalCost,   // .Add(agg2.TotalCost),
	}, nil
}
