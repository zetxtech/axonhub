// 职责: Store the price selected when an asynchronous video task is created.
// 关联文件:
//   internal/ent/schema/request.go
//   internal/server/biz/video.go
//   internal/server/biz/usage_log.go

package objects

type VideoBillingSnapshot struct {
	ModelID     string      `json:"modelId"`
	Price       *ModelPrice `json:"price,omitempty"`
	ReferenceID string      `json:"referenceId,omitempty"`
}
