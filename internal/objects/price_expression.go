// 职责: Validate and evaluate bounded pricing expressions.
// 关联文件:
//   internal/objects/price.go
//   internal/server/biz/cost_calc.go
// 注意事项: The expression result uses the same per-million scale as token prices.

package objects

import (
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
	"github.com/shopspring/decimal"
)

const maxPricingExpressionBytes = 4096

var pricingExpressionCache sync.Map

func pricingExpressionEnv(parameters map[string]any) map[string]any {
	return map[string]any{
		"tier": func(_ string, value float64) float64 { return value },
		"param": func(path string) any {
			var current any = parameters
			for _, part := range strings.Split(path, ".") {
				object, ok := current.(map[string]any)
				if !ok || part == "" {
					return nil
				}
				current, ok = object[part]
				if !ok {
					return nil
				}
			}
			return current
		},
		"fixed": func(amount float64) float64 { return amount * 1_000_000 },
		"min":   math.Min,
		"max":   math.Max,
		"abs":   math.Abs,
		"ceil":  math.Ceil,
		"floor": math.Floor,
	}
}

func compilePricingExpression(expression string) (*vm.Program, error) {
	if strings.TrimSpace(expression) == "" || len(expression) > maxPricingExpressionBytes {
		return nil, fmt.Errorf("expression must contain 1 to %d bytes", maxPricingExpressionBytes)
	}
	if cached, ok := pricingExpressionCache.Load(expression); ok {
		return cached.(*vm.Program), nil
	}
	program, err := expr.Compile(expression,
		expr.Env(pricingExpressionEnv(nil)),
		expr.AsFloat64(),
		expr.DisableAllBuiltins(),
		expr.MaxNodes(256),
	)
	if err != nil {
		return nil, err
	}
	pricingExpressionCache.Store(expression, program)
	return program, nil
}

func ValidatePricingExpression(expression string) error {
	_, err := compilePricingExpression(expression)
	return err
}

func EvaluatePricingExpression(expression string, parameters map[string]any) (decimal.Decimal, error) {
	program, err := compilePricingExpression(expression)
	if err != nil {
		return decimal.Zero, err
	}
	result, err := expr.Run(program, pricingExpressionEnv(parameters))
	if err != nil {
		return decimal.Zero, err
	}
	value, ok := result.(float64)
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return decimal.Zero, fmt.Errorf("expression result must be a finite non-negative number")
	}
	return decimal.NewFromFloat(value).Div(decimal.NewFromInt(1_000_000)), nil
}
