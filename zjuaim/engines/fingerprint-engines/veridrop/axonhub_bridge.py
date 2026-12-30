"""Veridrop detector orchestration for an AxonHub-owned channel transport."""
import asyncio
import json
import secrets
import time

import httpx
from fastapi import HTTPException, Request
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field, ConfigDict

from web.server import app
from relay_detector.core.models import ExecutionConfig, Mode, DetectorResult
from relay_detector.core.scorer import compute_total, effective_verdict, fatal_run_error
from relay_detector.protocols.openai.client import OpenAIAPIError, _sanitize_body
from relay_detector.protocols.openai.detectors import build_all
from relay_detector.protocols.openai import protocol_templates as native_templates
from relay_detector.protocols.openai.baseline import extract_openai_features, sanitize_openai_headers


MAX_JOBS = 8
MAX_PROBES = 48
JOB_SECONDS = 600
MAX_BODY = 350_000
JOBS = {}
# Discover the upstream verifier's actual native templates. This registry is
# evidence capability only: all generation transports use the same behavior suite.
NATIVE_TEMPLATES = {
    f"openai/{template.wire_api}": template
    for template in vars(native_templates).values()
    if isinstance(template, native_templates.ProtocolTemplate)
}

@app.middleware("http")
async def bound_bridge_body(request: Request, call_next):
    if request.url.path.startswith("/api/axonhub/") and request.method == "POST":
        try:
            size = int(request.headers.get("content-length", "-1"))
        except ValueError:
            size = -1
        if not 0 <= size <= 1 << 20:
            return JSONResponse(status_code=413, content={"detail": "bounded request body required"})
    return await call_next(request)

class StrictModel(BaseModel):
    model_config = ConfigDict(extra="forbid")

class Start(StrictModel):
    model: str = Field(min_length=1, max_length=256)
    api_format: str = Field(min_length=1, max_length=128)
    stream_policy: str = Field(default="unlimited", max_length=32)

class Reply(StrictModel):
    id: int
    status: int = Field(ge=0, le=599)
    api_format: str = Field(default="", max_length=128)
    raw: str = Field(default="", max_length=MAX_BODY)
    normalized: str = Field(default="", max_length=MAX_BODY)
    latency_ms: int = Field(default=0, ge=0, le=180000)
    error_code: str = Field(default="", max_length=100)
    headers: dict[str, str] = Field(default_factory=dict, max_length=16)

class Step(StrictModel):
    job: str = Field(min_length=20, max_length=100)
    reply: Reply | None = None
    cancel: bool = False

def obj(value):
    try:
        decoded = json.loads(value)
        return decoded if isinstance(decoded, dict) else None
    except (ValueError, TypeError):
        return None

def events(value):
    for line in value.splitlines():
        if not line.startswith("data:"):
            continue
        data = obj(line[5:].strip())
        if data is not None:
            yield data

class Job:
    def __init__(self, cfg):
        self.cfg = cfg
        self.id = secrets.token_urlsafe(24)
        self.created = time.monotonic()
        self.pending = None
        self.future = None
        self.count = 0
        self.result = None
        self.stop = None
        self.native = []
        self.task = None
        self.native_template = NATIVE_TEMPLATES.get(cfg.api_format)
        self.detector = ""
        self.base_url = "axonhub-selected-channel"

    async def exchange(self, body):
        if self.stop or self.count >= MAX_PROBES:
            self.stop = self.stop or "probe budget exceeded"
            raise RuntimeError(self.stop)
        self.count += 1
        body = _sanitize_body(dict(body))
        body.pop("request_timeout_s", None)
        body["model"] = self.cfg.model
        self.future = asyncio.get_running_loop().create_future()
        self.pending = {"id": self.count, "body": body, "detector": self.detector}
        try:
            reply = await asyncio.wait_for(self.future, timeout=145)
        finally:
            self.pending = None
            self.future = None
        if reply.status in (401, 403, 429) or reply.error_code in ("FORBIDDEN", "ACCESS_DENIED"):
            self.stop = "upstream access denied or rate-limited"
            raise OpenAIAPIError(reply.status, self.stop)
        if reply.status == 0 or reply.api_format != self.cfg.api_format:
            self.stop = "channel transport failed or protocol changed"
            raise RuntimeError(self.stop)
        if not 200 <= reply.status < 300:
            raise OpenAIAPIError(reply.status, "upstream returned an error")
        return reply

    def observe(self, reply):
        template = self.native_template
        if template is None:
            return
        native = obj(reply.raw)
        # A streamed provider may include an original completed response object.
        # Do not synthesize one or validate an unrelated compatibility envelope.
        if native is None:
            for event in events(reply.raw):
                candidates = [event, *(v for v in event.values() if isinstance(v, dict))]
                for candidate in candidates:
                    if candidate.get("object") == template.response_object:
                        native = candidate
        if native is None:
            return
        wire_api = template.wire_api
        validation = native_templates.validate_openai_payload(wire_api, native, request_model=self.cfg.model).to_dict()
        safe_headers = sanitize_openai_headers(httpx.Headers(reply.headers))
        try:
            features = extract_openai_features(wire_api, native, safe_headers)
        except (TypeError, ValueError, AttributeError):
            features = {"extraction_error": "malformed provider response"}
        self.native.append({"detector": self.detector, "validation": validation, "features": features})

    async def chat_completions_create(self, **body):
        body["stream"] = False
        reply = await self.exchange(body)
        self.observe(reply)
        response = obj(reply.normalized)
        if self.detector == "token_billing":
            raw = obj(reply.raw)
            if raw is None or self.native_template is None or raw.get("object") != self.native_template.response_object:
                raise ValueError("native billing evidence unavailable")
            response = raw
        if response is None:
            raise ValueError("gateway could not decode the channel response")
        return body, response, httpx.Headers(sanitize_openai_headers(httpx.Headers(reply.headers))), reply.latency_ms

    async def chat_completions_stream(self, **body):
        body["stream"] = True
        reply = await self.exchange(body)
        self.observe(reply)
        # AxonHub already captures the full response. No per-token timestamps
        # can be recovered, so no TTFT result is produced from these chunks.
        stream = reply.raw if self.detector == "token_billing" else reply.normalized
        found = False
        for chunk in events(stream):
            found = True
            yield chunk, reply.latency_ms
        if not found:
            raise ValueError("channel did not return decodable streaming events")

    def native_result(self):
        fmt = self.cfg.api_format
        if not self.native:
            return DetectorResult(name="protocol", display_name="原生协议规范性", status="skip", score=0, weight=15,
                details={"skip_reason": "No applicable native template or original complete provider envelope was available"})
        score = sum(item["validation"]["score"] for item in self.native) / len(self.native)
        issues = [issue for item in self.native for issue in item["validation"]["issues"]]
        critical = sum(issue.get("severity") == "critical" for issue in issues)
        return DetectorResult(name="protocol", display_name="原生协议规范性", status="pass" if score >= 80 and critical == 0 else "fail",
            score=score, weight=15, details={"api_format": fmt, "evidence": "original_provider_response", "observations": len(self.native),
                "critical_issue_count": critical, "issues": issues[:30], "samples": self.native[:8]})

    async def run(self):
        results = []
        cfg = ExecutionConfig.for_mode(Mode.FULL, max_concurrent=1)
        native_chat_billing = self.native_template is not None and self.native_template.response_object == "chat.completion"
        try:
            for d in build_all():
                d.config = cfg
                self.detector = d.name
                if d.name == "protocol":
                    continue
                if self.stop:
                    results.append(d.skip(self.stop))
                    continue
                if not d.applies_to(self.cfg.model):
                    results.append(d.skip("model-excluded"))
                    continue
                if d.name == "long_context":
                    results.append(d.skip("long-context-not-requested"))
                    continue
                if d.name == "token_billing" and (not native_chat_billing or self.cfg.stream_policy in ("require", "forbid")):
                    results.append(d.skip("native Chat Completions usage fingerprint not applicable"))
                    continue
                if d.name == "integrity" and self.cfg.stream_policy in ("require", "forbid"):
                    results.append(d.skip("channel requires or forbids streaming; independent modes unavailable"))
                    continue
                r = await d._timed_run(self, self.cfg.model)
                if d.name == "function_calling" and r.status in ("pass", "fail"):
                    # The original detector also scores Chat-specific IDs and
                    # the Chat-envelope type. Neither is a model behavior.
                    checks = r.details.get("sub_checks", {})
                    semantic = ("has_tool_call", "name", "arguments_json")
                    if all(k in checks for k in semantic):
                        r.score = 100 * sum(checks[k].get("pass") is True for k in semantic) / len(semantic)
                        r.status = "pass" if r.score >= 70 else "fail"
                    else:
                        r.score, r.status = 0, "fail"
                    r.details["sub_checks"] = {k: checks[k] for k in semantic if k in checks}
                    r.details["excluded_checks"] = ["id_prefix", "type"]
                r.details["evidence"] = "original_provider_response" if d.name == "token_billing" else "gateway_compatibility"
                if self.stop:
                    r = d.skip(self.stop)
                results.append(r)
            results.append(self.native_result())
            run_error = self.stop or fatal_run_error(results)
            valid = [r for r in results if r.status in ("pass", "fail")]
            score = compute_total(valid) if valid and not run_error else None
            verdict = effective_verdict(score, valid) if score is not None else "unknown"
            self.result = {"verdict": verdict, "total_score": score, "score_scope": "applicable_checks",
                "suite": "shared_generation_behavior",
                "api_format": self.cfg.api_format, "tier_title": "AxonHub 渠道兼容性与原生协议证据",
                "tier_message": "适用项得分；行为检查使用 AxonHub 统一响应。适用的原生协议模板仅验证实际上游报文；不将转换结果或未运行项作为原生指纹。未运行完整加密签名或长上下文检测。",
                "run_error": run_error, "results": [r.model_dump(mode="json") for r in results],
                "performance": {"request_count": self.count, "ttft_ms": None}}
        except asyncio.CancelledError:
            raise
        except Exception:
            self.result = {"verdict": "unknown", "total_score": None, "api_format": self.cfg.api_format,
                "run_error": "detector orchestration failed", "results": []}

def prune():
    now = time.monotonic()
    for key, job in list(JOBS.items()):
        if now - job.created > JOB_SECONDS:
            if job.task and not job.task.done():
                job.task.cancel()
            JOBS.pop(key, None)

@app.post("/api/axonhub/start")
async def start(cfg: Start):
    prune()
    if len(JOBS) >= MAX_JOBS:
        raise HTTPException(429, "detector queue is busy")
    job = Job(cfg)
    JOBS[job.id] = job
    job.task = asyncio.create_task(asyncio.wait_for(job.run(), timeout=JOB_SECONDS))
    return {"job": job.id}

@app.post("/api/axonhub/step")
async def step(req: Step):
    prune()
    job = JOBS.get(req.job)
    if job is None:
        raise HTTPException(404, "detector job not found")
    if req.cancel:
        if job.task and not job.task.done():
            job.task.cancel()
        JOBS.pop(req.job, None)
        return {"status": "canceled"}
    if req.reply:
        if job.pending is None or job.future is None or job.future.done() or req.reply.id != job.pending["id"]:
            raise HTTPException(409, "stale detector reply")
        job.future.set_result(req.reply)
        # Do not offer the same action again as the awaiting task resumes.
        job.pending = None
    await asyncio.sleep(0)
    if job.result is not None:
        result = job.result
        JOBS.pop(req.job, None)
        return {"status": "done", "report": result}
    if job.task.done():
        JOBS.pop(req.job, None)
        return {"status": "error"}
    return {"status": "probe", "probe": job.pending} if job.pending else {"status": "running"}
