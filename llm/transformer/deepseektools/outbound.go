// 职责: Forward DeepSeek tools and collect their billable quantities.
// 关联文件:
//   llm/transformer/deepseektools/inbound.go
//   llm/metering.go
//   internal/server/biz/cost_calc.go
// 注意事项: Binary TTS is billed from the actual outbound text after a completed stream.

package deepseektools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

type Config struct {
	BaseURL        string
	EndpointPath   string
	APIKeyProvider auth.APIKeyProvider
}

type OutboundTransformer struct {
	config Config
	audio  transformer.Outbound
}

func NewOutboundTransformer(config Config) (*OutboundTransformer, error) {
	if config.BaseURL == "" || config.APIKeyProvider == nil {
		return nil, fmt.Errorf("base URL and API key provider are required")
	}
	config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "v1")
	audio, err := openai.NewOutboundTransformerWithConfig(&openai.Config{
		PlatformType: openai.PlatformOpenAI, BaseURL: config.BaseURL, APIKeyProvider: config.APIKeyProvider,
	})
	if err != nil {
		return nil, err
	}
	return &OutboundTransformer{config: config, audio: audio}, nil
}

func (t *OutboundTransformer) APIFormat() llm.APIFormat { return llm.APIFormatDeepSeekTools }

func (t *OutboundTransformer) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	if req == nil || req.DeepSeekTool == nil {
		return nil, fmt.Errorf("%w: DeepSeek tool request is required", transformer.ErrInvalidRequest)
	}
	tool := req.DeepSeekTool
	switch tool.Kind {
	case "search", "fetch", "ocr", "asr", "tts":
	default:
		return nil, fmt.Errorf("%w: unsupported DeepSeek tool", transformer.ErrInvalidRequest)
	}
	path := strings.TrimRight(t.config.EndpointPath, "/")
	if path == "" {
		path = "/tools"
	}
	if strings.Contains(path, "{tool}") {
		path = strings.ReplaceAll(path, "{tool}", tool.Kind)
	} else {
		path += "/" + tool.Kind
	}
	headers := http.Header{"Content-Type": {tool.ContentType}, "Accept": {"application/json"}}
	if tool.Kind == "tts" {
		headers.Set("Accept", "*/*")
	}
	return &httpclient.Request{
		Method: http.MethodPost, URL: t.config.BaseURL + path,
		Headers: headers, ContentType: tool.ContentType, Body: tool.Body,
		Auth:        &httpclient.AuthConfig{Type: httpclient.AuthTypeBearer, APIKey: t.config.APIKeyProvider.Get(ctx)},
		RequestType: string(llm.RequestTypeDeepSeekTools), APIFormat: string(llm.APIFormatDeepSeekTools),
		TransformerMetadata: map[string]any{"deepseek_tool": tool.Kind},
	}, nil
}

func (t *OutboundTransformer) TransformResponse(_ context.Context, resp *httpclient.Response) (*llm.Response, error) {
	if resp == nil || resp.Request == nil || !json.Valid(resp.Body) {
		return nil, fmt.Errorf("%w: invalid DeepSeek tool response", transformer.ErrInvalidResponse)
	}
	kind, _ := resp.Request.TransformerMetadata["deepseek_tool"].(string)
	out := &llm.Response{
		RequestType:  llm.RequestTypeDeepSeekTools,
		APIFormat:    llm.APIFormatDeepSeekTools,
		DeepSeekTool: &llm.DeepSeekToolResponse{Body: resp.Body, ContentType: resp.Headers.Get("Content-Type")},
	}
	if gjson.GetBytes(resp.Body, "error").Exists() {
		return out, nil
	}

	metering := &llm.MeteringUsage{Requests: lo.ToPtr(int64(1)), Parameters: requestParameters(resp.Request.Body)}
	switch kind {
	case "search":
		results := gjson.GetBytes(resp.Body, "results")
		if !results.IsArray() {
			return out, nil
		}
		if len(results.Array()) == 0 {
			metering.Requests = lo.ToPtr(int64(0))
		}
	case "fetch":
		content := gjson.GetBytes(resp.Body, "content")
		if content.Type != gjson.String {
			return out, nil
		}
		if content.String() == "" {
			metering.Requests = lo.ToPtr(int64(0))
		}
	case "ocr":
		if n, ok := nonNegativeInteger(gjson.GetBytes(resp.Body, "page_count")); ok {
			metering.Pages = &n
		}
	case "asr":
		if n, ok := nonNegativeInteger(gjson.GetBytes(resp.Body, "duration_ms")); ok && n <= math.MaxInt64-999 {
			rounded := ((n + 999) / 1000) * 1000
			metering.AudioMilliseconds = &rounded
		}
	default:
		return out, nil
	}
	out.Usage = &llm.Usage{Metering: metering}
	return out, nil
}

func nonNegativeInteger(value gjson.Result) (int64, bool) {
	if value.Type != gjson.Number || value.Float() < 0 || value.Float() >= float64(math.MaxInt64) || math.Trunc(value.Float()) != value.Float() {
		return 0, false
	}
	return value.Int(), true
}

func requestParameters(body []byte) map[string]any {
	var params map[string]any
	_ = json.Unmarshal(body, &params)
	return params
}

func billableCharacters(body []byte) (int64, error) {
	text := gjson.GetBytes(body, "text")
	if text.Type != gjson.String || text.String() == "" {
		return 0, fmt.Errorf("TTS text is missing")
	}

	return llm.BillableCharacters(text.String()), nil
}

func (t *OutboundTransformer) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	copy := *req
	copy.APIFormat = string(llm.APIFormatOpenAISpeech)
	return t.audio.TransformStream(ctx, &copy, stream)
}

func (t *OutboundTransformer) AggregateStreamChunks(ctx context.Context, req *httpclient.Request, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	copy := *req
	copy.APIFormat = string(llm.APIFormatOpenAISpeech)
	body, meta, err := t.audio.AggregateStreamChunks(ctx, &copy, chunks)
	if err != nil || !meta.Completed {
		return body, meta, err
	}
	hasAudio := false
	for _, chunk := range chunks {
		if chunk != nil && chunk.IsBinaryAudioChunk() && (len(chunk.Data) > 0 || chunk.Size > 0) {
			hasAudio = true
			break
		}
	}
	if !hasAudio {
		return body, meta, nil
	}
	characters, err := billableCharacters(req.Body)
	if err != nil {
		return nil, llm.ResponseMeta{}, err
	}
	meta.Usage = &llm.Usage{Metering: &llm.MeteringUsage{
		Requests: lo.ToPtr(int64(1)), BillableCharacters: &characters, Parameters: requestParameters(req.Body),
	}}
	return body, meta, nil
}

func (t *OutboundTransformer) TransformError(ctx context.Context, err *httpclient.Error) *llm.ResponseError {
	return t.audio.TransformError(ctx, err)
}

func (t *OutboundTransformer) AllowPassThroughBody(context.Context, *llm.Request, *httpclient.Request) bool {
	return false
}

func (t *OutboundTransformer) AllowPassThroughResponse(context.Context, *llm.Request, *httpclient.Request) bool {
	return false
}
