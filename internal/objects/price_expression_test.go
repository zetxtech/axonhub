// 职责: Verify pricing-expression compatibility and input bounds.
// 关联文件:
//   internal/objects/price_expression.go
//   internal/objects/price.go

package objects

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPricingExpressionCharacters(t *testing.T) {
	expression := `tier("characters", (param("metadata.deepseek_tools.billable_characters") == nil ? 0 : param("metadata.deepseek_tools.billable_characters")) * 26.25)`
	require.NoError(t, ValidatePricingExpression(expression))
	parameters := map[string]any{"metadata": map[string]any{"deepseek_tools": map[string]any{"billable_characters": float64(10000)}}}
	amount, err := EvaluatePricingExpression(expression, parameters)
	require.NoError(t, err)
	require.Equal(t, "0.2625", amount.String())
	amount, err = EvaluatePricingExpression(expression, nil)
	require.NoError(t, err)
	require.True(t, amount.IsZero())
}

func TestPricingExpressionRejectsInvalidResults(t *testing.T) {
	for _, expression := range []string{"", strings.Repeat("1", maxPricingExpressionBytes+1), `tier("x", -1)`, `tier("x", 1 / 0)`, `unknown()`} {
		_, err := EvaluatePricingExpression(expression, nil)
		require.Error(t, err, expression)
	}
}
