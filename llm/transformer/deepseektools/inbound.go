// 职责: Accept DeepSeek standalone tool requests and preserve their native responses.
// 关联文件:
//   llm/transformer/deepseektools/outbound.go
//   llm/deepseek_tools.go
//   internal/server/api/openai.go

package deepseektools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

const (
	maxASRFileBytes = 8 * 1024 * 1024
	maxOCRFileBytes = 100 * 1024 * 1024
)

type InboundTransformer struct{}

func NewInboundTransformer() *InboundTransformer { return &InboundTransformer{} }

func (t *InboundTransformer) APIFormat() llm.APIFormat { return llm.APIFormatDeepSeekTools }

func (t *InboundTransformer) TransformRequest(_ context.Context, req *httpclient.Request) (*llm.Request, error) {
	if req == nil || len(req.Body) == 0 {
		return nil, fmt.Errorf("%w: request body is empty", transformer.ErrInvalidRequest)
	}
	kind := strings.TrimPrefix(strings.TrimSuffix(req.Path, "/"), "/v1/tools/")
	switch kind {
	case "search", "fetch", "ocr", "asr", "tts":
	default:
		return nil, fmt.Errorf("%w: unsupported DeepSeek tool", transformer.ErrInvalidRequest)
	}

	model := "deepseek-" + kind
	contentType := req.Headers.Get("Content-Type")
	var body []byte
	var err error
	if kind == "ocr" || kind == "asr" {
		body, contentType, req.JSONBody, err = normalizeMultipart(req.Body, contentType, model, kind)
	} else {
		body, err = normalizeJSON(req.Body, contentType, model)
	}
	if err != nil {
		return nil, err
	}

	return &llm.Request{
		Model:        model,
		Messages:     []llm.Message{},
		Stream:       lo.ToPtr(kind == "tts"),
		RawRequest:   req,
		RequestType:  llm.RequestTypeDeepSeekTools,
		APIFormat:    llm.APIFormatDeepSeekTools,
		DeepSeekTool: &llm.DeepSeekToolRequest{Kind: kind, Body: body, ContentType: contentType},
	}, nil
}

func normalizeJSON(body []byte, contentType, model string) ([]byte, error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" {
		return nil, fmt.Errorf("%w: expected application/json", transformer.ErrInvalidRequest)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("%w: invalid JSON body", transformer.ErrInvalidRequest)
	}
	if raw, ok := fields["model"]; ok {
		var name string
		if json.Unmarshal(raw, &name) != nil || name != model {
			return nil, fmt.Errorf("%w: model must match the tool endpoint", transformer.ErrInvalidRequest)
		}
		delete(fields, "model")
		return json.Marshal(fields)
	}
	return body, nil
}

func normalizeMultipart(body []byte, contentType, model, kind string) ([]byte, string, []byte, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, "", nil, fmt.Errorf("%w: expected multipart/form-data", transformer.ErrInvalidRequest)
	}
	fileLimit := int64(maxOCRFileBytes)
	if kind == "asr" {
		fileLimit = maxASRFileBytes
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var result bytes.Buffer
	writer := multipart.NewWriter(&result)
	logBody := make(map[string]any)
	files := 0
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", nil, fmt.Errorf("%w: invalid multipart body", transformer.ErrInvalidRequest)
		}
		name := part.FormName()
		if name == "model" && part.FileName() == "" {
			value, err := io.ReadAll(io.LimitReader(part, 257))
			if err != nil || string(value) != model {
				return nil, "", nil, fmt.Errorf("%w: model must match the tool endpoint", transformer.ErrInvalidRequest)
			}
			continue
		}
		if name == "file" && part.FileName() != "" {
			files++
			if files > 1 {
				return nil, "", nil, fmt.Errorf("%w: multiple files are not allowed", transformer.ErrInvalidRequest)
			}
			dst, err := writer.CreatePart(part.Header)
			if err != nil {
				return nil, "", nil, err
			}
			written, err := io.Copy(dst, io.LimitReader(part, fileLimit+1))
			if err != nil || written == 0 || written > fileLimit {
				return nil, "", nil, fmt.Errorf("%w: invalid file size", transformer.ErrInvalidRequest)
			}
			logBody["file"] = fmt.Sprintf("<file bytes: %d>", written)
			continue
		}
		if part.FileName() != "" {
			return nil, "", nil, fmt.Errorf("%w: unexpected file field", transformer.ErrInvalidRequest)
		}
		value, err := io.ReadAll(io.LimitReader(part, 4097))
		if err != nil || len(value) > 4096 {
			return nil, "", nil, fmt.Errorf("%w: invalid multipart field", transformer.ErrInvalidRequest)
		}
		if err := writer.WriteField(name, string(value)); err != nil {
			return nil, "", nil, err
		}
		logBody[name] = string(value)
	}
	if files != 1 {
		return nil, "", nil, fmt.Errorf("%w: file is required", transformer.ErrInvalidRequest)
	}
	if kind == "ocr" && logBody["purpose"] == nil {
		return nil, "", nil, fmt.Errorf("%w: purpose is required", transformer.ErrInvalidRequest)
	}
	if err := writer.Close(); err != nil {
		return nil, "", nil, err
	}
	logJSON, err := json.Marshal(logBody)
	return result.Bytes(), writer.FormDataContentType(), logJSON, err
}

func (t *InboundTransformer) TransformResponse(ctx context.Context, resp *llm.Response) (*httpclient.Response, error) {
	if resp != nil && resp.Speech != nil {
		return openai.NewSpeechInboundTransformer().TransformResponse(ctx, resp)
	}
	if resp == nil || resp.DeepSeekTool == nil || len(resp.DeepSeekTool.Body) == 0 {
		return nil, fmt.Errorf("%w: empty DeepSeek tool response", transformer.ErrInvalidResponse)
	}
	contentType := resp.DeepSeekTool.ContentType
	if contentType == "" {
		contentType = "application/json"
	}
	return &httpclient.Response{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {contentType}}, Body: resp.DeepSeekTool.Body}, nil
}

func (t *InboundTransformer) TransformStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return openai.NewSpeechInboundTransformer().TransformStream(ctx, stream)
}

func (t *InboundTransformer) AggregateStreamChunks(ctx context.Context, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return openai.NewSpeechInboundTransformer().AggregateStreamChunks(ctx, chunks)
}

func (t *InboundTransformer) TransformError(ctx context.Context, err error) *httpclient.Error {
	return openai.NewInboundTransformer().TransformError(ctx, err)
}
