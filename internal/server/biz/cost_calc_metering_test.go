// 职责: Verify non-token pricing units and missing measurement handling.
// 关联文件:
//   internal/server/biz/cost_calc.go
//   llm/metering.go

package biz

import (
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

func TestMeteredPricing(t *testing.T) {
	unitPrice := func(value string) objects.Pricing {
		return objects.Pricing{Mode: objects.PricingModeUsagePerUnit, UsagePerUnit: lo.ToPtr(decimal.RequireFromString(value))}
	}
	tests := []struct {
		name     string
		usage    *llm.MeteringUsage
		code     objects.PriceItemCode
		pricing  objects.Pricing
		quantity int64
		want     string
	}{
		{"per request", &llm.MeteringUsage{Requests: lo.ToPtr(int64(1))}, objects.PriceItemCodeRequests,
			objects.Pricing{Mode: objects.PricingModeFlatFee, FlatFee: lo.ToPtr(decimal.RequireFromString("0.5"))}, 1, "0.5"},
		{"unbillable request", &llm.MeteringUsage{Requests: lo.ToPtr(int64(0))}, objects.PriceItemCodeRequests,
			objects.Pricing{Mode: objects.PricingModeFlatFee, FlatFee: lo.ToPtr(decimal.RequireFromString("0.5"))}, 0, "0"},
		{"fractional video seconds", &llm.MeteringUsage{VideoMilliseconds: lo.ToPtr(int64(3400))}, objects.PriceItemCodeVideoMilliseconds, unitPrice("0.1"), 3400, "0.34"},
		{"audio seconds", &llm.MeteringUsage{AudioMilliseconds: lo.ToPtr(int64(4000))}, objects.PriceItemCodeAudioMilliseconds, unitPrice("0.01"), 4000, "0.04"},
		{"pages", &llm.MeteringUsage{Pages: lo.ToPtr(int64(3))}, objects.PriceItemCodePages, unitPrice("0.000225"), 3, "0.000675"},
		{"characters per million", &llm.MeteringUsage{BillableCharacters: lo.ToPtr(int64(10000))}, objects.PriceItemCodeCharacters, unitPrice("26.25"), 10000, "0.2625"},
		{"tiered video seconds", &llm.MeteringUsage{VideoMilliseconds: lo.ToPtr(int64(3400))}, objects.PriceItemCodeVideoMilliseconds,
			objects.Pricing{Mode: objects.PricingModeTiered, UsageTiered: &objects.TieredPricing{Tiers: []objects.PriceTier{
				{UpTo: lo.ToPtr(int64(2)), PricePerUnit: decimal.RequireFromString("0.1")},
				{PricePerUnit: decimal.RequireFromString("0.2")},
			}}}, 3400, "0.48"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			price := objects.ModelPrice{Items: []objects.ModelPriceItem{{ItemCode: tc.code, Pricing: tc.pricing}}}
			items, total, err := ComputeUsageCostChecked(&llm.Usage{Metering: tc.usage}, price, time.Now())
			require.NoError(t, err)
			require.Equal(t, tc.want, total.String())
			require.Len(t, items, 1)
			require.Equal(t, tc.quantity, items[0].Quantity)
		})
	}
}

func TestMeteredPricingRejectsUnknownOrNegativeQuantity(t *testing.T) {
	price := objects.ModelPrice{Items: []objects.ModelPriceItem{{
		ItemCode: objects.PriceItemCodePages,
		Pricing:  objects.Pricing{Mode: objects.PricingModeFlatFee, FlatFee: lo.ToPtr(decimal.NewFromInt(1))},
	}}}
	for _, metering := range []*llm.MeteringUsage{nil, {}, {Pages: lo.ToPtr(int64(-1))}} {
		_, _, err := ComputeUsageCostChecked(&llm.Usage{Metering: metering}, price, time.Now())
		require.Error(t, err)
	}
}

func TestMeteredPricingExpressionUsesTrustedCharacters(t *testing.T) {
	expression := `tier("characters", (param("metadata.deepseek_tools.billable_characters") == nil ? 0 : param("metadata.deepseek_tools.billable_characters")) * 26.25)`
	price := objects.ModelPrice{Items: []objects.ModelPriceItem{{
		ItemCode: objects.PriceItemCodeCharacters,
		Pricing:  objects.Pricing{Mode: objects.PricingModeExpression, Expression: &expression},
	}}}
	usage := &llm.Usage{Metering: &llm.MeteringUsage{
		BillableCharacters: lo.ToPtr(int64(10000)),
		Parameters:         map[string]any{"metadata": map[string]any{"deepseek_tools": map[string]any{"billable_characters": float64(1)}}},
	}}
	items, total, err := ComputeUsageCostChecked(usage, price, time.Now())
	require.NoError(t, err)
	require.Equal(t, "0.2625", total.String())
	require.Equal(t, int64(10000), items[0].Quantity)
}
