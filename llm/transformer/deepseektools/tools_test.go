// 职责: Verify DeepSeek tool protocol translation and billing quantities.
// 关联文件:
//   llm/transformer/deepseektools/inbound.go
//   llm/transformer/deepseektools/outbound.go

package deepseektools

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func testOutbound(t *testing.T) *OutboundTransformer {
	t.Helper()
	out, err := NewOutboundTransformer(Config{BaseURL: "https://api.deepseek.com", APIKeyProvider: auth.NewStaticKeyProvider("key")})
	require.NoError(t, err)
	return out
}

func TestDeepSeekJSONTools(t *testing.T) {
	for _, tc := range []struct {
		kind, request, response string
		requests                int64
	}{
		{"search", `{"query":"test"}`, `{"results":[{"title":"result"}]}`, 1},
		{"search", `{"query":"test"}`, `{"results":[]}`, 0},
		{"fetch", `{"url":"https://example.com"}`, `{"content":"content"}`, 1},
		{"fetch", `{"url":"https://example.com"}`, `{"content":""}`, 0},
	} {
		t.Run(tc.kind+tc.response, func(t *testing.T) {
			ctx := context.Background()
			in := NewInboundTransformer()
			request, err := in.TransformRequest(ctx, &httpclient.Request{
				Path: "/v1/tools/" + tc.kind, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(tc.request),
			})
			require.NoError(t, err)
			require.Equal(t, "deepseek-"+tc.kind, request.Model)
			out := testOutbound(t)
			upstream, err := out.TransformRequest(ctx, request)
			require.NoError(t, err)
			require.Equal(t, "https://api.deepseek.com/v1/tools/"+tc.kind, upstream.URL)
			response, err := out.TransformResponse(ctx, &httpclient.Response{Request: upstream, Body: []byte(tc.response)})
			require.NoError(t, err)
			require.Equal(t, tc.requests, *response.Usage.Metering.Requests)
			wire, err := in.TransformResponse(ctx, response)
			require.NoError(t, err)
			require.JSONEq(t, tc.response, string(wire.Body))
		})
	}
}

func TestDeepSeekMultipartTools(t *testing.T) {
	for _, kind := range []string{"ocr", "asr"} {
		t.Run(kind, func(t *testing.T) {
			var payload bytes.Buffer
			writer := multipart.NewWriter(&payload)
			require.NoError(t, writer.WriteField("model", "deepseek-"+kind))
			if kind == "ocr" {
				require.NoError(t, writer.WriteField("purpose", "text_recognition"))
			}
			file, err := writer.CreateFormFile("file", "test.bin")
			require.NoError(t, err)
			_, err = file.Write([]byte("payload"))
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			in := NewInboundTransformer()
			request, err := in.TransformRequest(context.Background(), &httpclient.Request{
				Path: "/v1/tools/" + kind, Headers: http.Header{"Content-Type": {writer.FormDataContentType()}}, Body: payload.Bytes(),
			})
			require.NoError(t, err)
			_, params, err := mime.ParseMediaType(request.DeepSeekTool.ContentType)
			require.NoError(t, err)
			form, err := multipart.NewReader(bytes.NewReader(request.DeepSeekTool.Body), params["boundary"]).ReadForm(1024)
			require.NoError(t, err)
			require.Empty(t, form.Value["model"])
			require.Len(t, form.File["file"], 1)
			fileContent, err := form.File["file"][0].Open()
			require.NoError(t, err)
			data, err := io.ReadAll(fileContent)
			require.NoError(t, err)
			require.NoError(t, fileContent.Close())
			require.Equal(t, "payload", string(data))
			require.NotContains(t, string(request.RawRequest.JSONBody), "payload")

			out := testOutbound(t)
			upstream, err := out.TransformRequest(context.Background(), request)
			require.NoError(t, err)
			body := `{"duration_ms":3200,"text":"hello"}`
			if kind == "ocr" {
				body = `{"page_count":3,"pages":[{}, {}, {}]}`
			}
			response, err := out.TransformResponse(context.Background(), &httpclient.Response{Request: upstream, Body: []byte(body)})
			require.NoError(t, err)
			if kind == "ocr" {
				require.EqualValues(t, 3, *response.Usage.Metering.Pages)
			} else {
				require.EqualValues(t, 4000, *response.Usage.Metering.AudioMilliseconds)
			}
		})
	}
}

func TestDeepSeekOCRBodyErrorIsNotBilled(t *testing.T) {
	out := testOutbound(t)
	response, err := out.TransformResponse(context.Background(), &httpclient.Response{
		Request: &httpclient.Request{TransformerMetadata: map[string]any{"deepseek_tool": "ocr"}},
		Body:    []byte(`{"error":{"message":"recognition failed"}}`),
	})
	require.NoError(t, err)
	require.Nil(t, response.Usage)
}

func TestDeepSeekTTSBillingAfterCompletedBinaryStream(t *testing.T) {
	out := testOutbound(t)
	req := &httpclient.Request{Body: []byte(`{"text":"你好 A"}`)}
	chunks := []*httpclient.StreamEvent{{Type: "audio/wav", Data: []byte("audio")}, {Type: httpclient.BinaryStreamDoneEventType}}
	_, meta, err := out.AggregateStreamChunks(context.Background(), req, chunks)
	require.NoError(t, err)
	require.True(t, meta.Completed)
	require.EqualValues(t, 6, *meta.Usage.Metering.BillableCharacters)
	_, meta, err = out.AggregateStreamChunks(context.Background(), req, chunks[:1])
	require.NoError(t, err)
	require.Nil(t, meta.Usage)
}

func TestDeepSeekRejectsMismatchedModel(t *testing.T) {
	_, err := NewInboundTransformer().TransformRequest(context.Background(), &httpclient.Request{
		Path: "/v1/tools/search", Headers: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{"model":"another-model","query":"test"}`),
	})
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "model"))
	require.Equal(t, llm.RequestType("deepseek_tools"), llm.RequestTypeDeepSeekTools)
}
