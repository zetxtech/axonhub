// 职责: Carry non-token billing quantities between adapters and the accounting service.
// 关联文件:
//   llm/model.go
//   internal/server/biz/cost_calc.go
// 注意事项: Durations are measured in milliseconds so fractional seconds remain exact.

package llm

import "unicode"

// BillableCharacters counts billable characters with the provider convention:
// a Chinese character counts as two units, every other character as one.
func BillableCharacters(text string) int64 {
	var total int64

	for _, r := range text {
		total++
		if unicode.Is(unicode.Han, r) {
			total++
		}
	}

	return total
}

// MeteringUsage contains confirmed, billable quantities. A nil quantity means
// it is unknown, while a pointer to zero represents a confirmed zero quantity.
type MeteringUsage struct {
	Requests           *int64
	AudioMilliseconds  *int64
	VideoMilliseconds  *int64
	Pages              *int64
	BillableCharacters *int64
	Parameters         map[string]any
}
