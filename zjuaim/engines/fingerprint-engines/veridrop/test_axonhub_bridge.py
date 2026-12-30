"""Offline tests against the actual pinned Veridrop detector implementation."""
import asyncio
import json

import httpx
from axonhub_bridge import app, JOBS

MODEL = "fixture-model"

def sample(body, fmt, fake_native=False):
    text = "pong"
    if body.get("messages"):
        prompt = str(body["messages"][-1].get("content", ""))
        if "HTTP status 418" in prompt:
            text = "418 means I am a teapot."
        elif "veridrop stream check" in prompt:
            text = "veridrop stream check"
        if body.get("response_format"):
            text = '{"ok":true,"nonce":"openai-detector"}'
    tools = body.get("tools")
    msg = {"role": "assistant", "content": text}
    finish = "stop"
    if tools:
        msg = {"role": "assistant", "content": None, "tool_calls": [{"id": "native-tool-1" if fmt != "openai/chat_completions" else "call_test",
            "type": "function", "function": {"name": "get_current_weather", "arguments": '{"city":"Boston","unit":"celsius"}'}}]}
        finish = "tool_calls"
    usage = {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}
    canonical = {"id":"chatcmpl-test", "object":"chat.completion", "created":1, "model":MODEL,
                 "choices":[{"index":0,"message":msg,"finish_reason":finish}],"usage":usage}
    outputs = [{"id":"msg_test","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":text,"annotations":[]}]}]
    if tools:
        outputs = [{"id":"fc_test","type":"function_call","status":"completed","call_id":"call_test","name":"get_current_weather","arguments":'{"city":"Boston","unit":"celsius"}'}]
    native = {"id":"resp_test","object":"response","created_at":1,"status":"completed","model":MODEL,"output":outputs,
              "usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}
    if fmt == "openai/chat_completions" or fake_native:
        native = canonical
    elif fmt != "openai/responses":
        native = {"model":MODEL,"native_fixture":True}
    if body.get("stream"):
        chunk = {"id":"chatcmpl-test","object":"chat.completion.chunk","created":1,"model":MODEL,
                 "choices":[{"index":0,"delta":{"content":text},"finish_reason":finish}],"usage":usage}
        norm = "data: "+json.dumps(chunk)+"\n\ndata: [DONE]\n\n"
        if fmt == "openai/chat_completions":
            raw = norm
        elif fmt == "openai/responses" and not fake_native:
            raw = "event: response.completed\ndata: "+json.dumps({"type":"response.completed","response":native})+"\n\n"
        else:
            raw = "data: "+json.dumps(native)+"\n\n"
    else:
        raw, norm = json.dumps(native), json.dumps(canonical)
    return raw, norm

async def exercise(client, fmt, fake=False, denied=False):
    s = await client.post("/api/axonhub/start",json={"model":MODEL,"api_format":fmt,"stream_policy":"unlimited"})
    assert s.status_code==200, s.text
    job=s.json()["job"]
    reply=None
    count=0
    for _ in range(200):
        step=await client.post("/api/axonhub/step",json={"job":job,**({"reply":reply} if reply else {})})
        reply=None
        assert step.status_code==200, step.text
        data=step.json()
        if data["status"]=="done":
            report=data["report"]
            assert count==report["performance"]["request_count"]
            checks={r["name"]:r for r in report["results"]}
            if denied:
                assert count==1 and report["total_score"] is None and report["run_error"]
            else:
                assert count>=5 and checks["basic_request"]["status"]=="pass"
                assert checks["function_calling"]["status"]=="pass"
                assert checks["structured_output"]["status"]=="pass"
                if fmt=="openai/responses":
                    assert checks["protocol"]["status"]==("fail" if fake else "pass"), checks["protocol"]
                    assert checks["protocol"]["details"]["evidence"]=="original_provider_response"
                    assert checks["token_billing"]["status"]=="skip"
                elif fmt=="openai/chat_completions":
                    assert checks["protocol"]["status"]=="pass"
                else:
                    assert checks["protocol"]["status"]=="skip"
                assert report["performance"]["ttft_ms"] is None
            return
        if data["status"]=="probe":
            probe=data["probe"]; count+=1
            assert probe["body"]["model"]==MODEL and count==probe["id"]
            assert "api_key" not in probe["body"] and "base_url" not in probe["body"]
            raw,norm=sample(probe["body"],fmt,fake)
            reply={"id":probe["id"],"status":403 if denied else 200,"api_format":fmt,"raw":raw,"normalized":norm,"latency_ms":1}
        else:
            await asyncio.sleep(.001)
    raise AssertionError("job failed to finish")

async def main():
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app),base_url="http://test") as client:
        for fmt in ("openai/responses","openai/chat_completions","anthropic/messages","gemini/contents","gemini/interactions","ollama/chat","future/text_generation"):
            await exercise(client,fmt)
        await exercise(client,"openai/responses",fake=True)
        await exercise(client,"openai/responses",denied=True)
        assert not JOBS
        print("Passed native Responses, native Chat, 5 converted or future native formats, wrong raw Responses fingerprint, and 403 stop")
if __name__=="__main__":
    asyncio.run(main())
