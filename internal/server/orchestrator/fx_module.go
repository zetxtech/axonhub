package orchestrator

import (
	"github.com/looplj/axonhub/internal/server/biz"
	rt "github.com/looplj/axonhub/internal/server/realtime"
	"go.uber.org/fx"
)

var Module = fx.Module("orchestrator",
	fx.Provide(NewDefaultSelector),
	fx.Provide(NewRealtimeService),
	fx.Provide(func() rt.Dialer { return rt.SecureDialer{} }),
	fx.Provide(NewCandidateSelectorDiagnostics),
	fx.Provide(NewChannelLimiterManager),
	fx.Provide(func(svc *biz.ProviderQuotaService) ProviderQuotaStatusProvider { return svc }),
	fx.Invoke(wireSelectorModalityCapabilities),
)

// wireSelectorModalityCapabilities gives the selector read access to model
// capability metadata. It is optional wiring: selectors without a capability
// source simply skip modality-aware routing.
func wireSelectorModalityCapabilities(selector *DefaultSelector, catalog *biz.CatalogService) {
	selector.ModalityCapabilities = catalog
}
