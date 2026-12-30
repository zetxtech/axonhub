// Purpose: HTTP sidecar that runs Dubias (lmfpd-sdk, MIT) number-fingerprint
// detection server-side for the AxonHub channel fingerprint plugin.
// Related files:
//   zjuaim/engines/fingerprint-engines/docker-compose.yml (this repository)
//   /home/admin/services/axonhub/tools/channel-fingerprint/plugin/ui/fingerprint/app.js
// Notes:
//   The plugin calls this service through the AxonHub bridge; API keys are kept
//   in memory for the lifetime of one job and never written to disk or logs.
//   Routes sit behind traefik's strip-prefix, so the paths here are bare.

import http from "node:http";
import { randomUUID } from "node:crypto";
import { loadDetector, generateChallenges, parseNumbers } from "lmfpd-sdk";

const PORT = Number(process.env.PORT || 4700);
const DATA_DIR = process.env.DATA_DIR || "/data";
const MAX_JOBS = 200;
const MAX_INFLIGHT = 2;
const JOB_TIMEOUT_MS = Number(process.env.JOB_TIMEOUT_MS || 240_000);

const detector = await loadDetector({ source: DATA_DIR });

// ---------------------------------------------------------------- jobs

/** @type {Map<string, Job>} */
const jobs = new Map();
let inflight = 0;
/** @type {Array<() => void>} */
const waiting = [];

function pruneJobs() {
  while (jobs.size > MAX_JOBS) {
    const oldest = jobs.keys().next().value;
    jobs.delete(oldest);
  }
}

function acquireSlot() {
  if (inflight < MAX_INFLIGHT) {
    inflight += 1;
    return Promise.resolve();
  }
  return new Promise((resolve) => waiting.push(resolve));
}

function releaseSlot() {
  const next = waiting.shift();
  if (next) {
    next();
    return;
  }
  inflight -= 1;
}

async function runJob(job) {
  await acquireSlot();
  job.status = "running";
  job.startedAt = Date.now();
  try {
    const result = await detector.detect(
      {
        baseUrl: job.request.baseUrl,
        apiKey: job.request.apiKey,
        model: job.request.model,
        api: job.request.api || "chat_completions",
        count: 3,
        parallel: 3,
        stream: true,
        timeout: Math.round(JOB_TIMEOUT_MS / 1000),
      },
      {
        onSample: (index, sample) => {
          job.progress[index] = {
            state: sample.state,
            count: sample.count,
            expected_count: sample.expected_count,
          };
        },
      },
    );
    job.analysis = result.analysis;
    job.error = result.error;
    job.samples = result.samples.map((sample) => ({
      state: sample.state,
      count: sample.count,
      expected_count: sample.expected_count,
      first_byte_ms: sample.first_byte_ms,
    }));
  } catch (error) {
    job.error = String(error?.message ?? error);
  } finally {
    job.request.apiKey = "";
    job.status = "done";
    job.finishedAt = Date.now();
    releaseSlot();
  }
}

function submit(request) {
  const job = {
    id: randomUUID(),
    status: "queued",
    createdAt: Date.now(),
    request,
    progress: [],
    analysis: null,
    samples: [],
    error: null,
  };
  jobs.set(job.id, job);
  pruneJobs();
  runJob(job).catch(() => {});
  return job;
}

// ---------------------------------------------------------------- http

const json = (res, status, body) => {
  const payload = JSON.stringify(body);
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Content-Length": Buffer.byteLength(payload),
    "Cache-Control": "no-store",
  });
  res.end(payload);
};

async function readJSON(req) {
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > 64 * 1024) throw new Error("request body too large");
    chunks.push(chunk);
  }
  return JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}");
}

const server = http.createServer(async (req, res) => {
  try {
    const url = new URL(req.url, "http://localhost");
    const path = url.pathname;

    if (req.method === "GET" && path === "/healthz") {
      json(res, 200, { ok: true, builtAt: detector.builtAt, jobs: jobs.size, inflight, waiting: waiting.length });
      return;
    }

    if (req.method === "GET" && path === "/challenges") {
      json(res, 200, { challenges: generateChallenges(3) });
      return;
    }

    if (req.method === "POST" && path === "/analyze") {
      const body = await readJSON(req);
      const outputs = body.outputs;
      if (!Array.isArray(outputs) || outputs.length < 1 || outputs.length > 3 ||
          outputs.some((o) => !o || typeof o.text !== "string" || o.text.length > 16384 ||
            !Number.isSafeInteger(o.expected_count) || o.expected_count < 292 || o.expected_count > 332) ||
          new Set(outputs.map((o) => o.expected_count)).size !== outputs.length) {
        json(res, 400, { error: "One to three distinct, bounded challenge replies are required" });
        return;
      }
      const samples = outputs.map(({ text, expected_count }) => {
        const count = Math.min(parseNumbers(text).length, expected_count);
        return { state: count >= expected_count ? "complete" : count ? "truncated" : "failed", count, expected_count, first_byte_ms: null };
      });
      const analysis = detector.analyze(outputs.map(({ text, expected_count }) => ({text, expected_count})));
      json(res, 200, { built_at: detector.builtAt, analysis, samples, error: null });
      return;
    }

    if (req.method === "POST" && path === "/detect") {
      const body = await readJSON(req);
      const baseUrl = String(body.baseUrl ?? "").trim();
      const apiKey = String(body.apiKey ?? "").trim();
      const model = String(body.model ?? "").trim();
      const api = String(body.api ?? "chat_completions").trim();
      if (!baseUrl || !apiKey || !model) {
        json(res, 400, { error: "baseUrl, apiKey and model are required" });
        return;
      }
      const job = submit({ baseUrl, apiKey, model, api });
      json(res, 200, { job_id: job.id, status: job.status });
      return;
    }

    const statusMatch = path.match(/^\/status\/([0-9a-f-]+)$/);
    if (req.method === "GET" && statusMatch) {
      const job = jobs.get(statusMatch[1]);
      if (!job) {
        json(res, 404, { error: "job not found" });
        return;
      }
      json(res, 200, {
        job_id: job.id,
        status: job.status,
        created_at: job.createdAt,
        started_at: job.startedAt ?? null,
        finished_at: job.finishedAt ?? null,
        progress: job.progress,
        error: job.status === "done" ? job.error : null,
      });
      return;
    }

    const resultMatch = path.match(/^\/result\/([0-9a-f-]+)$/);
    if (req.method === "GET" && resultMatch) {
      const job = jobs.get(resultMatch[1]);
      if (!job) {
        json(res, 404, { error: "job not found" });
        return;
      }
      if (job.status !== "done") {
        json(res, 202, { job_id: job.id, status: job.status });
        return;
      }
      json(res, 200, {
        job_id: job.id,
        status: job.status,
        built_at: detector.builtAt,
        analysis: job.analysis,
        samples: job.samples,
        error: job.error,
      });
      return;
    }

    json(res, 404, { error: "not found" });
  } catch (error) {
    json(res, 500, { error: String(error?.message ?? error) });
  }
});

server.listen(PORT, () => {
  console.log(`fp-dubias listening on :${PORT} (bank built_at ${detector.builtAt}, data ${DATA_DIR})`);
});
