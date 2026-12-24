// 职责: 结算异步视频任务：终态后按冻结价格写入 usage log，幂等且推迟到任务结束时执行。
// 关联文件:
//
//	internal/server/biz/video.go
//	internal/server/biz/cost_calc.go
//	internal/server/biz/quota.go
//	internal/server/orchestrator/video_billing_capture.go
//
// 注意事项:
//
//	结算以请求行的 video_billing_pending 为锁；同一任务只会结算一次。
//	时长优先取上游返回值，缺失时回退到创建请求的 seconds。

package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/llm"
)

const (
	// videoBillingRetention bounds how long an unsettled task keeps awaiting
	// settlement. Older tasks are closed without a charge and logged.
	videoBillingRetention = 7 * 24 * time.Hour
	// videoBillingScanLimit bounds one settlement scan.
	videoBillingScanLimit = 50
)

// SetVideoBillingSnapshot marks an asynchronous video task as awaiting
// settlement and freezes the price accepted at creation time.
func (s *RequestService) SetVideoBillingSnapshot(ctx context.Context, task *ent.Request, snapshot *objects.VideoBillingSnapshot) error {
	if task == nil {
		return nil
	}

	update := s.entFromContext(ctx).Request.UpdateOneID(task.ID).SetVideoBillingPending(true)
	if snapshot != nil {
		update = update.SetVideoBilling(*snapshot)
	}

	return update.Exec(ctx)
}

// ClearVideoBillingPending drops the settlement marker, used when the provider
// never accepted the task.
func (s *RequestService) ClearVideoBillingPending(ctx context.Context, requestID int) error {
	return s.entFromContext(ctx).Request.UpdateOneID(requestID).SetVideoBillingPending(false).Exec(ctx)
}

// SettleVideoBilling writes the usage log of a terminal asynchronous video task
// exactly once. It reports whether this call performed the settlement.
func (s *VideoService) SettleVideoBilling(ctx context.Context, requestID int) (bool, error) {
	settled := false

	ctx = authz.WithSystemBypass(ctx, "settle-video-billing")

	err := s.RequestService.RunInTransaction(ctx, func(txCtx context.Context) error {
		db := s.RequestService.entFromContext(txCtx)

		task, err := db.Request.Get(txCtx, requestID)
		if err != nil {
			return err
		}

		if !task.VideoBillingPending {
			return nil
		}

		video, ok := decodeVideoBillingResponse(task.ResponseBody)
		if !ok {
			return nil
		}

		billable := false

		switch strings.ToLower(strings.TrimSpace(video.Status)) {
		case "succeeded":
			billable = true
		case "failed", "canceled", "cancelled":
			billable = false
		default:
			// Still running: keep the request awaiting settlement.
			return nil
		}

		usage, err := videoSettlementUsage(task, video)
		if err != nil {
			return err
		}

		// A billable task must price cleanly before the marker is cleared, so a
		// missing measurement keeps it pending for a later retry instead of
		// silently recording an unbilled usage log.
		if billable {
			if err := s.checkVideoBillingPrice(txCtx, task, usage); err != nil {
				return err
			}
		}

		// Guarded update: only the writer that clears the marker owns the
		// settlement, so concurrent polls and scans cannot bill twice.
		claimed, err := db.Request.Update().
			Where(request.IDEQ(task.ID), request.VideoBillingPending(true)).
			SetVideoBillingPending(false).
			Save(txCtx)
		if err != nil {
			return err
		}

		if claimed == 0 {
			return nil
		}

		settled = true

		if !billable {
			return nil
		}

		return s.createVideoUsageLog(txCtx, task, usage)
	})
	if err != nil {
		return false, err
	}

	if settled {
		log.Info(ctx, "settled video task billing", log.Int("request_id", requestID))
	}

	return settled, nil
}

// SettlePendingVideoBilling settles asynchronous video tasks whose client
// stopped polling, and closes tasks that outlived the retention window.
func (s *VideoService) SettlePendingVideoBilling(ctx context.Context) error {
	ctx = authz.WithSystemBypass(ctx, "scan-video-billing")

	db := s.RequestService.entFromContext(ctx)
	now := xtime.UTCNow()

	tasks, err := db.Request.Query().
		Where(
			request.VideoBillingPending(true),
			request.ExternalIDNEQ(""),
			request.CreatedAtGT(now.Add(-videoBillingRetention)),
		).
		Order(ent.Asc(request.FieldID)).
		Limit(videoBillingScanLimit).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to load pending video billing tasks: %w", err)
	}

	for _, task := range tasks {
		if video, ok := decodeVideoBillingResponse(task.ResponseBody); !ok || !videoTerminal(video.Status) {
			if _, err := s.GetTask(ctx, task.ID); err != nil {
				log.Warn(ctx, "failed to poll pending video task",
					log.Int("request_id", task.ID),
					log.Cause(err))
			}
		}

		if _, err := s.SettleVideoBilling(ctx, task.ID); err != nil {
			log.Warn(ctx, "failed to settle video billing",
				log.Int("request_id", task.ID),
				log.Cause(err))
		}
	}

	if err := s.expireStaleVideoBilling(ctx, now); err != nil {
		return err
	}

	return nil
}

// expireStaleVideoBilling closes tasks that never reached a terminal provider
// state, so their reservations stop counting.
func (s *VideoService) expireStaleVideoBilling(ctx context.Context, now time.Time) error {
	db := s.RequestService.entFromContext(ctx)

	stale, err := db.Request.Query().
		Where(
			request.VideoBillingPending(true),
			request.CreatedAtLTE(now.Add(-videoBillingRetention)),
		).
		Order(ent.Asc(request.FieldID)).
		Limit(videoBillingScanLimit).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to load stale video billing tasks: %w", err)
	}

	for _, task := range stale {
		if err := s.RequestService.ClearVideoBillingPending(ctx, task.ID); err != nil {
			log.Warn(ctx, "failed to expire video billing", log.Int("request_id", task.ID), log.Cause(err))
			continue
		}

		log.Warn(ctx, "video task outlived the billing retention window without a terminal result",
			log.Int("request_id", task.ID),
			log.String("external_id", task.ExternalID))
	}

	return nil
}

// videoBillingModelID returns the channel model recorded for the task, which is
// the key both the price lookup and the usage log use.
func (s *VideoService) videoBillingModelID(ctx context.Context, task *ent.Request) (string, error) {
	execution, err := s.RequestService.entFromContext(ctx).RequestExecution.Query().
		Where(requestexecution.RequestID(task.ID)).
		Order(ent.Desc(requestexecution.FieldID)).
		First(ctx)
	if err == nil && execution.ModelID != "" {
		return execution.ModelID, nil
	}

	if err != nil && !ent.IsNotFound(err) {
		return "", fmt.Errorf("failed to load the video request execution: %w", err)
	}

	return task.ModelID, nil
}

// checkVideoBillingPrice verifies that the accepted price can price the measured
// usage. A price that needs a measurement the task never produced (for example a
// per-second price without any duration) fails the settlement, so the task stays
// pending and a later poll can retry. A model without any price settles without
// a cost, matching the behavior of synchronous requests.
func (s *VideoService) checkVideoBillingPrice(ctx context.Context, task *ent.Request, usage *llm.Usage) error {
	if snapshot := task.VideoBilling; snapshot.Price != nil {
		if _, _, err := ComputeUsageCostChecked(usage, *snapshot.Price, time.Now()); err != nil {
			return fmt.Errorf("cannot price video task %d: %w", task.ID, err)
		}

		return nil
	}

	modelID, err := s.videoBillingModelID(ctx, task)
	if err != nil {
		return err
	}

	price, _, ok := s.RequestService.UsageLogService.ResolveModelPrice(ctx, task.ChannelID, modelID)
	if !ok {
		return nil
	}

	if _, _, err := ComputeUsageCostChecked(usage, price, time.Now()); err != nil {
		return fmt.Errorf("cannot price video task %d: %w", task.ID, err)
	}

	return nil
}

func (s *VideoService) createVideoUsageLog(ctx context.Context, task *ent.Request, usage *llm.Usage) error {
	modelID, err := s.videoBillingModelID(ctx, task)
	if err != nil {
		return err
	}

	params := CreateUsageLogParams{
		RequestID:     task.ID,
		ProjectID:     task.ProjectID,
		ChannelID:     task.ChannelID,
		ActualModelID: modelID,
		Usage:         usage,
		Source:        usagelog.Source(task.Source),
		Format:        task.Format,
	}

	if task.APIKeyID != 0 {
		params.APIKeyID = &task.APIKeyID
	}

	snapshot := task.VideoBilling
	if snapshot.Price != nil {
		_, err := s.RequestService.UsageLogService.CreateUsageLogWithPrice(ctx, params, *snapshot.Price, snapshot.ReferenceID)
		return err
	}

	_, err = s.RequestService.UsageLogService.CreateUsageLog(ctx, params)

	return err
}

func decodeVideoBillingResponse(body objects.JSONRawMessage) (*llm.VideoResponse, bool) {
	if len(body) == 0 {
		return nil, false
	}

	var video llm.VideoResponse
	if err := json.Unmarshal(body, &video); err != nil {
		return nil, false
	}

	if strings.TrimSpace(video.Status) == "" {
		return nil, false
	}

	return &video, true
}

func videoTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "succeeded", "failed", "canceled", "cancelled":
		return true
	default:
		return false
	}
}

// videoSettlementUsage charges one successful task: it counts as one request
// and, when a duration is known, adds the video milliseconds.
func videoSettlementUsage(task *ent.Request, video *llm.VideoResponse) (*llm.Usage, error) {
	metering := &llm.MeteringUsage{Requests: lo.ToPtr(int64(1))}

	seconds, ok := videoDurationSeconds(video)
	if !ok {
		seconds, ok = requestedVideoSeconds(task)
	}

	if ok && seconds > 0 {
		milliseconds := int64(math.Round(seconds * 1000))
		metering.VideoMilliseconds = &milliseconds
	}

	return &llm.Usage{Metering: metering}, nil
}

func videoDurationSeconds(video *llm.VideoResponse) (float64, bool) {
	if video == nil || video.Duration == nil {
		return 0, false
	}

	seconds, err := strconv.ParseFloat(strings.TrimSpace(*video.Duration), 64)
	if err != nil || seconds <= 0 {
		return 0, false
	}

	return seconds, true
}

func requestedVideoSeconds(task *ent.Request) (float64, bool) {
	if task == nil || len(task.RequestBody) == 0 {
		return 0, false
	}

	value := gjson.GetBytes(task.RequestBody, "seconds")

	switch value.Type {
	case gjson.String:
		seconds, err := strconv.ParseFloat(strings.TrimSpace(value.String()), 64)
		if err != nil || seconds <= 0 {
			return 0, false
		}

		return seconds, true
	case gjson.Number:
		seconds := value.Float()
		if seconds <= 0 {
			return 0, false
		}

		return seconds, true
	default:
		return 0, false
	}
}
