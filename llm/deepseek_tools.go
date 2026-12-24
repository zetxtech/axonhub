// 职责: Carry DeepSeek standalone tool requests and responses through the gateway.
// 关联文件:
//   llm/model.go
//   llm/transformer/deepseektools/inbound.go
//   llm/transformer/deepseektools/outbound.go

package llm

type DeepSeekToolRequest struct {
	Kind        string `json:"kind"`
	Body        []byte `json:"-"`
	ContentType string `json:"content_type"`
}

type DeepSeekToolResponse struct {
	Body        []byte `json:"-"`
	ContentType string `json:"content_type"`
}
