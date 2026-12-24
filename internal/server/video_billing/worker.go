// 职责: 周期结算异步视频任务并清理过期的配额预占。
// 关联文件:
//
//	internal/server/biz/video_billing.go
//	internal/server/biz/quota.go
//
// 注意事项: 结算本身按请求幂等，扫描重复执行不会重复计费。

package video_billing

import (
	"context"
	"time"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

// ScanInterval keeps the settlement lag of never-polled tasks small relative to
// generation time.
const ScanInterval = 2 * time.Minute

type Params struct {
	fx.In

	Ent          *ent.Client
	VideoService *biz.VideoService
	QuotaService *biz.QuotaService
}

type Worker struct {
	ent          *ent.Client
	videoService *biz.VideoService
	quotaService *biz.QuotaService
}

func NewWorker(params Params) *Worker {
	return &Worker{
		ent:          params.Ent,
		videoService: params.VideoService,
		quotaService: params.QuotaService,
	}
}

func (w *Worker) RegisterScheduledTasks(ctx context.Context, s *scheduler.Scheduler) error {
	ctx = authz.WithSystemBypass(ctx, "video-billing-register")

	return s.Register(ctx, scheduler.TaskSpec{
		Name:        "video-billing",
		Description: "Settle asynchronous video task billing and purge expired quota reservations",
		FixRate:     ScanInterval,
	}, w.runScanWithSystemContext)
}

func (w *Worker) runScanWithSystemContext(ctx context.Context) {
	ctx = authz.WithSystemBypass(ctx, "video-billing-scan")
	ctx = ent.NewContext(ctx, w.ent)

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	if err := w.videoService.SettlePendingVideoBilling(ctx); err != nil {
		log.Error(ctx, "Video billing scan failed", log.Cause(err))
	}

	if w.quotaService == nil {
		return
	}

	if purged, err := w.quotaService.PurgeExpiredQuotaReservations(ctx); err != nil {
		log.Warn(ctx, "Failed to purge expired quota reservations", log.Cause(err))
	} else if purged > 0 {
		log.Debug(ctx, "Purged expired quota reservations", log.Int("count", purged))
	}
}
