// 职责: 渠道指纹检测页面的全部逻辑：读取渠道、组合本地/Dubias/Veridrop 三类引擎探测、汇总判定并保存历史。
// 关联文件:
//   plugin/ui/fingerprint/index.html
//   plugin/ui/fingerprint/dataset.js
//   plugin/manifest.json
// 注意事项:
//   本地探针经宿主 axonhub.fetch 直连上游（15 秒/请求限制）。
//   Dubias 样本走宿主原生渠道；评分服务只接收数字回答。Veridrop 经服务器侧引擎执行。
//   报告写入插件 KV（namespace=reports），密钥绝不写入记录。

import DATASET from "./dataset.js";

const axonhub = window.axonhub;
const KV_NAMESPACE = "reports";
const BASELINE_TEXT = DATASET.baseline;
const MATCH_THRESHOLD = DATASET.matchThreshold;
const UNKNOWN_THRESHOLD = DATASET.unknownThreshold;
const DEFAULT_DUBIAS_URL = "https://aiapi.zjuaim.com/fp-dubias";
const DEFAULT_VERIDROP_URL = "https://aiapi.zjuaim.com/fp-veridrop";
const VERIDROP_POLL_MS = 500;
const VERIDROP_TIMEOUT_MS = 580000;

const CLAIM_RULES = [
  { group: "deepseek", re: /deepseek/ },
  { group: "qwen", re: /qwen|tongyi/ },
  { group: "zhipu", re: /glm|chatglm|zhipu/ },
  { group: "moonshot", re: /kimi|moonshot/ },
  { group: "anthropic", re: /claude|anthropic/ },
  { group: "google", re: /gemini/ },
  { group: "nvidia", re: /nemotron/ },
  { group: "openai", re: /gpt|(^|[^a-z])o[1-9]([^a-z0-9]|$)/ },
  { group: "meta", re: /llama/ },
  { group: "mistral", re: /mistral|mixtral|magistral|devstral|codestral/ },
  { group: "xai", re: /grok/ },
];

// 检查项按标准检测套件的三大类归组：真伪与行为 / 能力项 / 协议与计费。
const EVIDENCE_CATEGORIES = {
  connectivity: "authenticity",
  key: "authenticity",
  transport: "authenticity",
  tokenizer: "authenticity",
  "resp-id": "authenticity",
  "echo-model": "authenticity",
  "usage-shape": "authenticity",
  "fingerprint-field": "authenticity",
  models: "authenticity",
  identity: "authenticity",
  "engine-tip": "authenticity",
  tools: "capability",
  json: "capability",
  logprobs: "capability",
  stream: "protocol",
  billing: "protocol",
  completeness: "protocol",
  error: "protocol",
};

const EVIDENCE_CATEGORY_LABELS = {
  authenticity: "真伪与行为",
  capability: "能力项",
  protocol: "协议与计费",
};

const GROUPS = {
  openai: { label: "OpenAI（GPT 系）", refs: ["openai-o200k", "openai-cl100k"], dubias: ["gpt", "openai", "o1", "o3", "o4"] },
  deepseek: { label: "DeepSeek", refs: ["deepseek"], dubias: ["deepseek"] },
  qwen: { label: "Qwen（通义千问）", refs: ["qwen"], dubias: ["qwen", "tongyi"] },
  zhipu: { label: "GLM（智谱）", refs: ["glm"], dubias: ["glm", "zhipu", "chatglm"] },
  meta: { label: "Llama / Meta 系", refs: ["llama3"], dubias: ["llama", "meta"] },
  mistral: { label: "Mistral 系", refs: ["mistral"], dubias: ["mistral", "mixtral", "magistral"] },
  anthropic: { label: "Claude（Anthropic）", refs: [], dubias: ["claude", "anthropic"] },
  google: { label: "Gemini（Google）", refs: [], dubias: ["gemini", "google"] },
  moonshot: { label: "Kimi（月之暗面）", refs: [], dubias: ["kimi", "moonshot"] },
  nvidia: { label: "NVIDIA 自研（Nemotron 等）", refs: [], dubias: ["nemotron", "nvidia"] },
  xai: { label: "Grok（xAI）", refs: [], dubias: ["grok"] },
  other: { label: "未知/其他", refs: [], dubias: [] },
};

const LOCAL_STEPS = [
  { id: "channel", title: "读取渠道配置" },
  { id: "baseline", title: "连通性基线" },
  { id: "tokenizer", title: "分词器指纹（3 次探针）" },
  { id: "tools", title: "函数调用" },
  { id: "json", title: "结构化输出（JSON 模式）" },
  { id: "logprobs", title: "logprobs 支持" },
  { id: "models", title: "上游模型列表（/models）" },
  { id: "error", title: "错误文案指纹" },
  { id: "stream", title: "流式结构" },
];

const DUBIAS_STEPS = [
  { id: "dubias", title: "Dubias 数字指纹（服务器引擎）" },
];

const VERIDROP_STEPS = [
  { id: "veridrop", title: "Veridrop 协议检测（服务器引擎）" },
];

const $ = (sel) => document.querySelector(sel);

const state = {
  channels: [],
  channel: null,
  channelSelection: 0,
  entries: new Map(),
  steps: new Map(),
  running: false,
  report: null,
  config: {},
  context: {},
};
function esc(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
}

function truncate(value, limit) {
  const text = String(value ?? "");
  if (text.length <= limit) return text;
  return text.slice(0, limit) + `\n…（已截断，共 ${text.length} 字符）`;
}

function fmtTime(iso) {
  try {
    return new Date(iso).toLocaleString();
  } catch {
    return iso;
  }
}

function pickClaim(model) {
  const lower = String(model ?? "").toLowerCase();
  for (const rule of CLAIM_RULES) {
    if (rule.re.test(lower)) return rule.group;
  }
  return "other";
}

// 按声称的模型类型选择本地检查项（对齐各家族的标准检测套件）：
// - 分词器指纹只对有公开参考词表的家族运行（GPT/DeepSeek/Qwen/GLM/Llama/Mistral），
//   Claude/Gemini 等无参考词表的家族不跑该项。
// - Claude（anthropic）走 Claude 套件：没有函数调用/logprobs 项；加密级深度项
//   （思维签名验证/身份一致性/行为签名/PDF/长上下文）由 Veridrop 引擎执行。
// - Gemini 套件没有分词器/logprobs 项。
function localProbePlan(claim) {
  const hasRefs = (GROUPS[claim]?.refs ?? []).length > 0;
  return {
    claim,
    tokenizer: hasRefs,
    tools: claim !== "anthropic",
    json: true,
    logprobs: claim === "openai" || hasRefs,
    stream: true,
    claudeTip: claim === "anthropic",
  };
}

function localStepEnabled(id, plan) {
  if (!plan) return true;
  switch (id) {
    case "tokenizer":
      return plan.tokenizer;
    case "tools":
      return plan.tools;
    case "json":
      return plan.json;
    case "logprobs":
      return plan.logprobs;
    default:
      return true;
  }
}

function groupLabel(group) {
  return (GROUPS[group] || GROUPS.other).label;
}

async function gql(query, variables) {
  const result = await axonhub.graphql(query, variables ?? {});
  if (result.errors?.length) {
    throw new Error(result.errors.map((e) => e.message).join("；"));
  }
  return result.data;
}

// ---------------------------------------------------------------- combobox

// 自定义可搜索下拉：原生 <select> 不能搜索、选项多时不好用。
// - filterable: 输入框内容用于过滤选项；allowCustom 时未选中的输入文本也作为值；
// - filterable 为 false 时输入框只读，点击/方向键展开选择。
function createCombobox({ root, filterable = true, allowCustom = false, onChange }) {
  const input = root.querySelector(".combo-input");
  const list = root.querySelector(".combo-list");
  const toggle = root.querySelector(".combo-toggle");
  const st = { options: [], value: "", label: "", open: false, active: -1, visible: [], disabled: false };

  function optLabel(o) {
    return o.label ?? o.value;
  }

  function matches(o, term) {
    if (!term) return true;
    return `${optLabel(o)} ${o.value} ${o.sub ?? ""}`.toLowerCase().includes(term);
  }

  function visibleOptions() {
    const term = filterable && st.open ? input.value.trim().toLowerCase() : "";
    // 已选中时输入框显示的是标签，不拿它当过滤词。
    const filtering = term && !(st.value && input.value === st.label);
    return st.options.filter((o) => matches(o, filtering ? term : ""));
  }

  function renderList() {
    st.visible = visibleOptions();
    if (st.active >= st.visible.length) st.active = st.visible.length - 1;
    list.innerHTML = "";
    if (!st.visible.length) {
      const empty = document.createElement("li");
      empty.className = "combo-empty";
      empty.textContent = allowCustom ? "无匹配项，将按输入内容使用" : "无匹配项";
      list.append(empty);
      return;
    }
    st.visible.forEach((o, index) => {
      const li = document.createElement("li");
      li.className = "combo-option" + (o.value === st.value ? " selected" : "") + (index === st.active ? " active" : "");
      li.setAttribute("role", "option");
      li.setAttribute("aria-selected", o.value === st.value ? "true" : "false");
      const main = document.createElement("span");
      main.textContent = optLabel(o);
      li.append(main);
      if (o.sub) {
        const sub = document.createElement("span");
        sub.className = "combo-sub";
        sub.textContent = o.sub;
        li.append(sub);
      }
      li.addEventListener("mousedown", (event) => {
        event.preventDefault();
        choose(o);
      });
      list.append(li);
    });
  }

  function setOpen(open) {
    if (st.disabled) return;
    st.open = open;
    input.setAttribute("aria-expanded", open ? "true" : "false");
    list.hidden = !open;
    if (open) {
      st.active = Math.max(0, st.visible.findIndex((o) => o.value === st.value));
      renderList();
      st.visible[st.active]?.scrollIntoView?.({ block: "nearest" });
    } else {
      st.active = -1;
      list.innerHTML = "";
    }
  }

  function choose(o) {
    st.value = o.value;
    st.label = optLabel(o);
    input.value = optLabel(o);
    setOpen(false);
    onChange?.(o);
  }

  function onInput() {
    if (!filterable) return;
    if (allowCustom) {
      st.value = input.value.trim();
      st.label = input.value.trim();
    } else {
      st.value = "";
      st.label = "";
    }
    setOpen(true);
    onChange?.({ value: st.value, label: st.label, custom: true });
  }

  function onKeydown(event) {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (!st.open) {
        setOpen(true);
        return;
      }
      if (!st.visible.length) return;
      const delta = event.key === "ArrowDown" ? 1 : -1;
      st.active = (st.active + delta + st.visible.length) % st.visible.length;
      renderList();
      st.visible[st.active]?.scrollIntoView?.({ block: "nearest" });
    } else if (event.key === "Enter") {
      if (st.open && st.visible[st.active]) {
        event.preventDefault();
        choose(st.visible[st.active]);
      }
    } else if (event.key === "Escape") {
      setOpen(false);
      if (!allowCustom) input.value = st.label;
    }
  }

  function onBlur() {
    // 延迟关闭，让选项的 mousedown 先处理。
    setTimeout(() => {
      if (!root.contains(document.activeElement)) {
        setOpen(false);
        if (!allowCustom) input.value = st.label;
        else if (st.value) input.value = st.label || st.value;
      }
    }, 120);
  }

  input.addEventListener("focus", () => {
    if (filterable && !allowCustom) input.select();
    setOpen(true);
  });
  input.addEventListener("click", () => setOpen(true));
  input.addEventListener("input", onInput);
  input.addEventListener("keydown", onKeydown);
  input.addEventListener("blur", onBlur);
  toggle?.addEventListener("mousedown", (event) => {
    event.preventDefault();
    if (st.disabled) return;
    if (st.open) setOpen(false);
    else {
      input.focus();
      setOpen(true);
    }
  });

  return {
    getValue: () => st.value,
    setOptions(options) {
      st.options = options ?? [];
      if (st.value && !st.options.some((o) => o.value === st.value)) {
        if (!allowCustom) {
          st.value = "";
          st.label = "";
          input.value = "";
        }
      }
      if (st.open) renderList();
    },
    setValue(value, { silent = false } = {}) {
      const hit = st.options.find((o) => o.value === value);
      if (hit) {
        st.value = hit.value;
        st.label = optLabel(hit);
        input.value = optLabel(hit);
      } else if (allowCustom) {
        st.value = value ?? "";
        st.label = value ?? "";
        input.value = value ?? "";
      } else {
        st.value = "";
        st.label = "";
        input.value = "";
      }
      if (!silent) onChange?.({ value: st.value, label: st.label });
    },
    setDisabled(disabled) {
      st.disabled = !!disabled;
      input.disabled = st.disabled;
      if (toggle) toggle.disabled = st.disabled;
      if (st.disabled) setOpen(false);
    },
    close: () => setOpen(false),
    focus: () => input.focus(),
  };
}

const combos = {};

function maskKey(key) {
  const text = String(key ?? "");
  if (text.length <= 10) return `${text.slice(0, 2)}…${text.slice(-2)}`;
  return `${text.slice(0, 6)}…${text.slice(-4)}`;
}

// ---------------------------------------------------------------- channels

function mergeChannelOptions(rows) {
  const channels = new Map(state.channels.map((ch) => [ch.id, ch]));
  for (const { id, name, type, status } of rows) channels.set(id, { id, name, type, status });
  state.channels = [...channels.values()];
  combos["channel-combo"].setOptions(
    state.channels.map((ch) => ({
      value: ch.id,
      label: ch.name,
      sub: ch.type + (ch.status === "enabled" ? "" : ` · ${ch.status}`),
    })),
  );
  combos["channel-combo"].setDisabled(false);
}

async function loadChannels() {
  const cursors = new Set();
  let cursor = null;
  for (;;) {
    const data = await gql(`query FingerprintChannels($after: Cursor) {
      channels(first: 100, after: $after) {
        edges { node { id name type status } }
        pageInfo { hasNextPage endCursor }
      }
    }`, { after: cursor });
    const connection = data.channels;
    mergeChannelOptions((connection?.edges ?? []).map(({ node }) => node));
    if (!connection?.pageInfo?.hasNextPage) break;
    cursor = connection.pageInfo.endCursor;
    if (!cursor || cursors.has(cursor)) throw new Error("渠道列表分页失败，请刷新重试。");
    cursors.add(cursor);
  }
}

async function loadChannel(id) {
  const data = await gql(`query FingerprintChannel($id: ID!) {
    channels(first: 1, where: { id: $id }) {
      edges { node {
        id name type baseURL status defaultTestModel
        supportedModels
        allModelEntries { requestModel actualModel source }
        credentials { apiKey apiKeys isOAuth }
        policies { stream }
        defaultEndpoints { apiFormat path baseURL }
        endpoints { apiFormat path baseURL }
      } }
    }
  }`, { id });
  return (data.channels?.edges ?? []).find(({ node }) => node.id === id)?.node ?? null;
}

function currentChannel() {
  const id = combos["channel-combo"].getValue();
  return state.channel?.id === id ? state.channel : null;
}

function channelKeys(ch) {
  const creds = ch?.credentials ?? {};
  const keys = [...(creds.apiKeys ?? [])];
  if (creds.apiKey) keys.unshift(creds.apiKey);
  return [...new Set(keys.filter(Boolean))];
}

function channelModelEntries(ch) {
  const entries = new Map();
  for (const entry of ch.allModelEntries ?? []) {
    if (entry.requestModel && entry.actualModel) entries.set(entry.requestModel, entry);
  }
  // Channel tests can select explicitly configured upstream models even when
  // their direct names are hidden from the normal gateway model catalogue.
  for (const model of ch.supportedModels ?? []) {
    if (model && !entries.has(model)) {
      entries.set(model, { requestModel: model, actualModel: model, source: "direct" });
    }
  }
  return entries;
}

async function onChannelChange(presetModel, preloadedChannel) {
  const selection = ++state.channelSelection;
  const id = combos["channel-combo"].getValue();
  state.channel = null;
  state.entries = new Map();
  const hint = $("#model-hint");
  const status = $("#run-status");
  hint.textContent = "";
  combos["model-combo"].setOptions([]);
  combos["model-combo"].setValue("", { silent: true });
  combos["model-combo"].setDisabled(true);
  combos["key-combo"].setOptions([]);
  combos["key-combo"].setValue("", { silent: true });
  combos["key-combo"].setDisabled(true);
  $("#key-manual").classList.add("hidden");
  $("#key-manual").value = "";
  if (!state.running) $("#run-button").disabled = true;
  if (!id) { status.textContent = ""; return; }
  status.textContent = "正在读取渠道配置…";
  let ch;
  try {
    ch = preloadedChannel?.id === id ? preloadedChannel : await loadChannel(id);
  } catch (error) {
    if (selection === state.channelSelection) status.textContent = `渠道加载失败：${error.message}`;
    return;
  }
  if (selection !== state.channelSelection || combos["channel-combo"].getValue() !== id) return;
  if (!ch) { status.textContent = "此渠道不存在或无权访问。"; return; }
  state.channel = ch;
  state.entries = channelModelEntries(ch);
  const modelOptions = [...state.entries.values()].map((entry) => ({
    value: entry.requestModel,
    label: entry.requestModel,
    sub: entry.requestModel !== entry.actualModel ? `→ ${entry.actualModel}` : entry.source,
  }));
  combos["model-combo"].setOptions(modelOptions);
  combos["model-combo"].setDisabled(false);

  const selectedModel = presetModel || ch.defaultTestModel || (modelOptions.length === 1 ? modelOptions[0].value : "");
  if (selectedModel && state.entries.has(selectedModel)) {
    combos["model-combo"].setValue(selectedModel, { silent: true });
    updateModelHint(ch);
    status.textContent = "";
  } else {
    status.textContent = selectedModel ? `模型 ${selectedModel} 不在当前渠道配置中，请重新选择。` : "";
  }

  const keys = channelKeys(ch);
  const keyOptions = keys.map((key, index) => ({
    value: key,
    label: `#${index + 1}  ${maskKey(key)}`,
    sub: index === 0 ? "默认" : "",
  }));
  keyOptions.push({ value: "__manual__", label: "手动输入密钥…" });
  combos["key-combo"].setOptions(keyOptions);
  combos["key-combo"].setDisabled(false);
  if (keys.length) combos["key-combo"].setValue(keys[0], { silent: true });
  else combos["key-combo"].setValue("__manual__", { silent: true });
  $("#key-manual").classList.toggle("hidden", keys.length > 0);
  if (!state.running) $("#run-button").disabled = false;
}

function onKeySelect(option) {
  const manual = $("#key-manual");
  if (option.value === "__manual__") {
    manual.classList.remove("hidden");
    manual.focus();
  } else {
    manual.classList.add("hidden");
    manual.value = "";
  }
}

function updateModelHint(channel = currentChannel()) {
  const value = combos["model-combo"].getValue().trim();
  const hint = $("#model-hint");
  const tokenizerCheckbox = $("#chk-tokenizer");
  // 无公开参考词表的家族（如 Claude/Gemini）不运行分词器指纹，直接禁用勾选。
  const plan = localProbePlan(pickClaim(resolveActualModel(value) || value));
  if (tokenizerCheckbox) {
    tokenizerCheckbox.disabled = !plan.tokenizer;
    tokenizerCheckbox.title = plan.tokenizer ? "" : "该模型类型暂无公开参考词表，不支持分词器指纹";
  }
  if (!channel || !value) {
    hint.textContent = "";
    return;
  }
  const entry = state.entries.get(value);
  if (entry && entry.requestModel !== entry.actualModel) {
    hint.textContent = `渠道映射：${entry.requestModel} → ${entry.actualModel}（按映射目标发送）`;
    return;
  }
  if (entry) {
    hint.textContent = `来源：${entry.source}`;
    return;
  }
  hint.textContent = "请选择此渠道已配置的模型。";
}

function resolveActualModel(value) {
  return state.entries.get(value)?.actualModel ?? "";
}
// ---------------------------------------------------------------- transport

function resolveCredentials(ch) {
  const manual = $("#key-manual").value.trim();
  if (manual) return { key: manual, origin: "手动输入" };
  const picked = combos["key-combo"].getValue();
  if (picked === "__manual__") return { key: "", origin: "无" };
  if (picked) return { key: picked, origin: "渠道密钥" };
  const keys = channelKeys(ch);
  if (keys.length) return { key: keys[0], origin: "渠道密钥" };
  return { key: "", origin: "无" };
}

async function bridgeFetch(url, { method = "GET", headers = {}, body } = {}) {
  const started = performance.now();
  try {
    const result = await axonhub.fetch(url, {
      method,
      headers,
      body: body === undefined ? undefined : body,
    });
    return {
      ok: true,
      status: result.status,
      headers: result.headers ?? {},
      body: result.body ?? "",
      latency: performance.now() - started,
    };
  } catch (error) {
    return {
      ok: false,
      code: error?.code ?? "UNKNOWN",
      message: error?.message ?? String(error),
      latency: performance.now() - started,
    };
  }
}

async function chatRequest(run, model, payload, background = false) {
  const { channel, key } = run;
  if (run.accessDenied) return { ok: false, code: "ACCESS_DENIED", message: "本次检测已停止" };
  if (typeof axonhub.fetchChannel !== "function") {
    return { ok: false, code: "INVALID_STATE", message: "请升级 AxonHub 后再使用渠道检测。" };
  }
  const started = performance.now();
  try {
    const requestModel = model === run.model ? (run.requestModel || model) : model;
    let result = await axonhub.fetchChannel(channel.id, key, JSON.stringify({ ...payload, model: requestModel }), background, run.apiFormat || undefined);
    if (background) {
      const jobID = parseJSON(result.body)?.jobID;
      if (result.status !== 202 || !jobID || typeof axonhub.pollChannelProbe !== "function") {
        return { ok: false, code: "INVALID_STATE", message: "请更新 AxonHub 渠道异步检测接口。" };
      }
      const deadline = Date.now() + 135000;
      while (Date.now() < deadline) {
        await sleep(1000);
        const poll = await axonhub.pollChannelProbe(jobID);
        if (poll.status === 202) continue;
        result = parseJSON(poll.body)?.result;
        if (poll.status !== 200 || !result) return { ok: false, code: "INVALID_STATE", message: "渠道采样结果无效。" };
        break;
      }
      if (result.status === 202) return { ok: false, code: "TIMEOUT", message: "渠道采样超时。" };
    }
    if (result.status === 401 || result.status === 403) run.accessDenied = true;
    return {
      ok: true,
      status: result.status,
      headers: result.headers ?? {},
      body: result.normalizedBody ?? "",
      rawBody: result.body ?? "",
      normalized: typeof result.normalizedBody === "string",
      apiFormat: result.apiFormat,
      latency: performance.now() - started,
    };
  } catch (error) {
    if (error?.code === "FORBIDDEN") run.accessDenied = true;
    return { ok: false, code: error?.code ?? "UNKNOWN", message: error?.message ?? String(error), latency: performance.now() - started };
  }
}

function parseJSON(text) {
  try {
    return JSON.parse(text);
  } catch {
    return null;
  }
}

function usageOf(body) {
  return parseJSON(body)?.usage ?? null;
}

function toolCallsOf(data) {
  return data?.choices?.[0]?.message?.tool_calls;
}

function contentOf(body) {
  const message = parseJSON(body)?.choices?.[0]?.message;
  if (!message) return "";
  if (typeof message.content === "string") return message.content;
  if (Array.isArray(message.content)) return message.content.map((part) => part?.text ?? "").join("");
  return "";
}

// 从 SSE 响应体拼接增量文本（choices[0].delta.content），用于流式一致性比对。
function collectStreamText(body) {
  let text = "";
  for (const line of String(body).split(/\r?\n/)) {
    const match = line.match(/^data:\s*(.+)$/);
    if (!match) continue;
    const payload = match[1].trim();
    if (!payload || payload === "[DONE]") continue;
    try {
      const data = JSON.parse(payload);
      const delta = data?.choices?.[0]?.delta;
      if (data?.type === "response.output_text.delta" && typeof data.delta === "string") text += data.delta;
      else if (typeof delta?.content === "string") text += delta.content;
    } catch {
      // 跳过无法解析的分片
    }
  }
  return text.trim();
}

function transportErrorNote(result) {
  switch (result.code) {
    case "TIMEOUT":
      return "宿主代理超时（15 秒），上游未在预算内返回";
    case "NETWORK_ERROR":
      return "网络不可达（该渠道可能依赖专属代理或域名被污染）";
    case "INVALID_STATE":
      return result.message || "渠道配置不可用";
    case "INVALID_ARGUMENT":
      return result.message || "渠道请求参数无效";
    case "FORBIDDEN":
      return "宿主拒绝了本次渠道访问";
    case "ACCESS_DENIED":
      return "上游拒绝访问，本次检测已停止";
    default:
      return `请求失败（${result.code}：${result.message}）`;
  }
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// ---------------------------------------------------------------- steps UI

function buildSteps(plan) {
  const defs = [];
  const local = $("#engine-local").checked;
  const dubias = $("#engine-dubias").checked;
  const veridrop = $("#engine-veridrop").checked;
  if (local) {
    for (const step of LOCAL_STEPS) {
      if (localStepEnabled(step.id, plan)) defs.push(step);
    }
  } else if (dubias || veridrop) {
    defs.push(...LOCAL_STEPS.slice(0,2));
  }
  if (dubias) defs.push(...DUBIAS_STEPS);
  if (veridrop) defs.push(...VERIDROP_STEPS);
  if (!defs.length) defs.push({ id: "none", title: "未选择任何引擎" });
  const list = $("#steps");
  list.innerHTML = "";
  state.steps = new Map();
  for (const step of defs) {
    const li = document.createElement("li");
    li.dataset.state = step.id === "channel" ? "pending" : "pending";
    li.innerHTML = `<span class="dot"></span><span class="title">${esc(step.title)}</span><span class="note"></span>`;
    list.append(li);
    state.steps.set(step.id, li);
  }
}

function setStep(id, stateName, note) {
  const li = state.steps.get(id);
  if (!li) return;
  li.dataset.state = stateName;
  const noteEl = li.querySelector(".note");
  if (noteEl && note !== undefined) noteEl.textContent = note;
}

// ---------------------------------------------------------------- evidence

function makeEvidence(id, title, status, weight, summary, detail) {
  return { id, title, status, weight, summary: summary ?? "", detail: detail ?? "" };
}

function scoreTokenizers(deltas) {
  const scores = DATASET.families.map((family) => {
    let distance = 0;
    let usable = true;
    family.expected.forEach((expected, index) => {
      const observed = deltas[`S${index + 1}`];
      if (observed === null || observed === undefined) {
        usable = false;
        return;
      }
      distance += Math.abs(observed - expected);
    });
    return { id: family.id, label: family.label, distance: usable ? distance : null };
  });
  scores.sort((a, b) => (a.distance ?? 1e9) - (b.distance ?? 1e9));
  return scores;
}

// ---------------------------------------------------------------- local probes

async function runLocal(run) {
  const { channel, key, model } = run;
  const evidence = [];
  const samples = {};

  if (!key) {
    setStep("baseline", "fail", "无可用密钥");
    evidence.push(
      makeEvidence("key", "密钥", "na", 0, "渠道没有已保存的密钥，且未填写手动密钥，无法探测。"),
    );
    return { evidence, samples, tokenizer: null, aborted: true };
  }
  setStep("baseline", "run");
  const baseline = await chatRequest(
    run,
    model,
    { messages: [{ role: "user", content: BASELINE_TEXT }], max_tokens: 8, temperature: 0 },
  );
  if (!baseline.ok) {
    setStep("baseline", "fail", transportErrorNote(baseline));
    evidence.push(makeEvidence("transport", "连通性", "na", 0, transportErrorNote(baseline)));
    return { evidence, samples, tokenizer: null, aborted: true, accessDenied: baseline.code === "FORBIDDEN" };
  }
  samples.response = truncate(baseline.rawBody, 1200);
  if (baseline.status < 200 || baseline.status >= 300) {
    const detail = truncate(String(baseline.rawBody).split(key).join("[redacted]"), 600);
    const denied = baseline.status === 401 || baseline.status === 403;
    const note = denied ? `HTTP ${baseline.status} · 上游拒绝访问` : `HTTP ${baseline.status}`;
    setStep("baseline", "fail", note);
    evidence.push(
      makeEvidence("transport", "连通性", "na", 0, `上游返回 ${note}，未获得模型响应。`, detail),
    );
    if (denied) samples.response = detail;
    return { evidence, samples, tokenizer: null, aborted: true, accessDenied: denied };
  }
  if (!baseline.normalized) {
    setStep("baseline", "fail", "已响应，但无法解析该协议");
    evidence.push(makeEvidence("transport", "连通性", "na", 0, `上游返回 HTTP ${baseline.status}，AxonHub 未能解析该响应。`));
    return { evidence, samples, tokenizer: null, aborted: true };
  }
  run.apiFormat = baseline.apiFormat;
  const baseUsage = usageOf(baseline.body);
  const baseData = parseJSON(baseline.rawBody);
  const baseTokens = baseUsage?.prompt_tokens;
  setStep("baseline", "done", `${Math.round(baseline.latency)} ms · HTTP 200 · ${baseline.apiFormat}`);
  evidence.push(
    makeEvidence(
      "connectivity",
      "连通性",
      "pass",
      0,
      `HTTP 200，${Math.round(baseline.latency)} ms；上游返回 id=${baseData?.id ?? "无"}。`,
    ),
  );

  let tokenizer = null;
  const plan = run.plan ?? { tokenizer: true, tools: true, json: true, logprobs: true };
  if (run.tokenizerProbe && plan.tokenizer) {
    setStep("tokenizer", "run");
    const deltas = {};
    let failed = null;
    if (baseTokens === null || baseTokens === undefined) {
      failed = "上游未返回 usage.prompt_tokens，无法比较计数差值";
    } else {
      for (const probe of DATASET.probes) {
        const resp = await chatRequest(
          run,
          model,
          {
            messages: [{ role: "user", content: BASELINE_TEXT + "\n" + probe.text }],
            max_tokens: 8,
            temperature: 0,
          },
        );
        if (!resp.ok || resp.status < 200 || resp.status >= 300) {
          failed = resp.ok ? `探针 ${probe.key} HTTP ${resp.status}` : transportErrorNote(resp);
          break;
        }
        const usage = usageOf(resp.body);
        if (usage?.prompt_tokens === undefined || usage?.prompt_tokens === null) {
          failed = `探针 ${probe.key} 未返回 prompt_tokens`;
          break;
        }
        deltas[probe.key] = usage.prompt_tokens - baseTokens;
      }
    }
    if (failed) {
      setStep("tokenizer", "skip", failed);
      evidence.push(makeEvidence("tokenizer", "分词器指纹", "na", 0, `无法完成：${failed}。`));
    } else {
      const scores = scoreTokenizers(deltas);
      const best = scores[0];
      tokenizer = { deltas, scores };
      const observed = DATASET.probes.map((p) => deltas[p.key]);
      samples.tokenizer = `observed deltas = [${observed.join(", ")}]\n${scores
        .map((s) => `${s.id}: ${s.distance === null ? "n/a" : s.distance}`)
        .join("\n")}`;
      const claimedRefs = GROUPS[run.claim]?.refs ?? [];
      const observedText = observed.join(" / ");
      if (best.distance === null) {
        setStep("tokenizer", "skip", "计数不完整");
      } else if (best.distance <= MATCH_THRESHOLD) {
        const claimedHit = claimedRefs.includes(best.id);
        if (claimedHit) {
          setStep("tokenizer", "done", `与 ${best.id} 距离 ${best.distance}`);
          evidence.push(
            makeEvidence(
              "tokenizer",
              "分词器指纹",
              "pass",
              3,
              `计数差值 [${observedText}] 与「${best.label}」吻合（L1=${best.distance}），支持声称的模型家族。`,
            ),
          );
        } else if (claimedRefs.length > 0) {
          setStep("tokenizer", "fail", `更像 ${best.id}（L1=${best.distance}）`);
          evidence.push(
            makeEvidence(
              "tokenizer",
              "分词器指纹",
              "fail",
              -4,
              `计数差值 [${observedText}] 与声称的「${groupLabel(run.claim)}」系词表不符，却与「${best.label}」（L1=${best.distance}）高度吻合——实际后端很可能不是声称的模型。`,
            ),
          );
        } else {
          setStep("tokenizer", "done", `命中 ${best.id}（L1=${best.distance}）`);
          evidence.push(
            makeEvidence(
              "tokenizer",
              "分词器指纹",
              "fail",
              -3,
              `声称的模型家族没有公开参考词表，但该上游的分词计数与「${best.label}」精确吻合（L1=${best.distance}），说明实际后端是已知的其它家族。`,
            ),
          );
        }
      } else if (best.distance <= UNKNOWN_THRESHOLD) {
        setStep("tokenizer", "done", `最接近 ${best.id}（L1=${best.distance}）`);
        evidence.push(
          makeEvidence(
            "tokenizer",
            "分词器指纹",
            "warn",
            claimedRefs.includes(best.id) ? 0.5 : -1,
            `计数差值 [${observedText}] 最接近「${best.label}」（L1=${best.distance}），但未达到强匹配阈值，可能被上游改写或计数不标准。`,
          ),
        );
      } else {
        setStep("tokenizer", "done", "未命中已知词表");
        evidence.push(
          makeEvidence(
            "tokenizer",
            "分词器指纹",
            "info",
            0,
            `计数差值 [${observedText}] 不在任何已知参考词表附近（最接近 ${best.id}，L1=${best.distance}）——可能是未收录的家族，也可能上游改写了请求或伪报了用量。`,
          ),
        );
      }
    }
  } else {
    setStep("tokenizer", "skip", run.tokenizerProbe ? "该模型类型暂无参考词表" : "已关闭");
  }

  if (run.structureProbe) {
    if (run.apiFormat !== "openai/chat_completions") run.plan.logprobs = false;
    await runStructureProbes(run, evidence, samples);
  } else {
    setStep("tools", "skip", "已关闭");
    setStep("json", "skip", "已关闭");
    setStep("logprobs", "skip", "已关闭");
    setStep("models", "skip", "已关闭");
    setStep("error", "skip", "已关闭");
    setStep("stream", "skip", "已关闭");
  }

  const baseKeys = baseData && typeof baseData === "object" ? Object.keys(baseData) : [];
  const usageKeys = baseData?.usage && typeof baseData.usage === "object" ? Object.keys(baseData.usage) : [];
  const nativeMessage = baseData?.choices?.[0]?.message
    ?? baseData?.output?.find((item) => item.type === "message")
    ?? baseData?.candidates?.[0]?.content;
  const messageKeys = nativeMessage ? Object.keys(nativeMessage) : [];
  const structural = `response keys: ${baseKeys.join(", ")}\nusage keys: ${usageKeys.join(", ")}\nmessage keys: ${messageKeys.join(", ")}\nresponse id: ${baseData?.id ?? "无"}\nresponse model: ${baseData?.model ?? "无"}\nsystem_fingerprint: ${baseData?.system_fingerprint ?? "无"}`;
  samples.structure = structural;

  // 计费字段：来自基线的客观用量检查（缺失、归零、总和不等均值得警惕）。
  const promptTokens = baseUsage?.prompt_tokens;
  const completionTokens = baseUsage?.completion_tokens;
  const totalTokens = baseUsage?.total_tokens;
  const baselineText = contentOf(baseline.body).trim();
  const billingIssues = [];
  let billingToleranceNote = "";
  if (promptTokens === undefined || promptTokens === null || !(promptTokens > 0)) billingIssues.push("prompt_tokens 缺失或为 0");
  if ((completionTokens === undefined || completionTokens === null || !(completionTokens > 0)) && baselineText) {
    billingIssues.push("有文本输出但 completion_tokens 缺失或为 0");
  }
  if (typeof totalTokens === "number" && typeof promptTokens === "number" && typeof completionTokens === "number") {
    // total 与 prompt+completion 允许小幅差异：推理/缓存等 token 的口径差异属正常，
    // 偏差超过 7% 才视为异常。
    const sum = promptTokens + completionTokens;
    const deviation = Math.abs(totalTokens - sum);
    const base = Math.max(totalTokens, sum, 1);
    const deviationPct = Math.round((deviation / base) * 1000) / 10;
    if (deviation > 0 && deviation / base > 0.07) {
      billingIssues.push(`total_tokens（${totalTokens}）与 prompt+completion（${sum}）相差 ${deviationPct}%，超出正常波动范围（7%）`);
    } else if (deviation > 0) {
      billingToleranceNote = `total 与 prompt+completion 相差 ${deviationPct}%，在正常范围内`;
    }
  }
  if (billingIssues.length) {
    evidence.push(makeEvidence("billing", "计费字段", "warn", -0.5, `用量计费字段异常：${billingIssues.join("；")}——注意伪报用量的可能。`));
  } else if (baseUsage) {
    evidence.push(
      makeEvidence(
        "billing",
        "计费字段",
        "pass",
        0.5,
        `用量计费字段完整（prompt ${promptTokens} / completion ${completionTokens} / total ${
          typeof totalTokens === "number" ? totalTokens : "未提供"
        }${billingToleranceNote ? `，${billingToleranceNote}` : ""}）。`,
      ),
    );
  }

  // 响应完整性：OpenAI 兼容响应的标准字段集合。
  const completenessIssues = [];
  const format = baseline.apiFormat;
  if (String(baseline.headers?.["content-type"] ?? "").includes("text/event-stream")) {
    // The configured channel can require streaming even for a non-stream probe.
  } else if (!baseData || typeof baseData !== "object") {
    completenessIssues.push("响应不是 JSON 对象");
  } else if (format === "openai/chat_completions") {
    if (!baseData.id || baseData.object !== "chat.completion" || !baseData.choices?.length) completenessIssues.push("缺少 Chat Completions 标准字段");
  } else if (format === "openai/responses") {
    if (!baseData.id || baseData.object !== "response" || !Array.isArray(baseData.output)) completenessIssues.push("缺少 Responses 标准字段");
  } else if (format === "anthropic/messages") {
    if (!baseData.id || baseData.type !== "message" || !Array.isArray(baseData.content)) completenessIssues.push("缺少 Messages 标准字段");
  } else if (format === "gemini/contents") {
    if (!Array.isArray(baseData.candidates)) completenessIssues.push("缺少 Gemini candidates");
  }
  if (completenessIssues.length) {
    evidence.push(makeEvidence("completeness", "响应完整性", "warn", -0.5, `原始响应：${completenessIssues.join("；")}。`));
  } else {
    evidence.push(makeEvidence("completeness", "响应完整性", "info", 0, `原始协议：${format}；响应可由 AxonHub 转换器解析。`));
  }

  // 响应 model 字段：与请求/声称不一致且指向其它家族时值得警惕。
  const responseModel = String(baseData?.model ?? "");
  if (responseModel && responseModel.toLowerCase() !== run.model.toLowerCase()) {
    const echoedGroup = pickClaim(responseModel);
    if (echoedGroup !== "other" && echoedGroup !== run.claim) {
      evidence.push(
        makeEvidence(
          "echo-model",
          "响应 model 字段",
          "warn",
          -1.5,
          `上游响应的 model 字段是「${responseModel}」（属于「${groupLabel(echoedGroup)}」），与请求/声称的「${groupLabel(run.claim)}」不符——上游没有按承诺路由。部分中转会改写该字段，指向其它家族时值得警惕，建议结合其它证据判断。`,
        ),
      );
    } else {
      evidence.push(
        makeEvidence(
          "echo-model",
          "响应 model 字段",
          "info",
          0,
          `上游响应的 model 字段为「${responseModel}」，与请求的「${run.model}」不同（常见于补充版本后缀），未指向其它模型家族。`,
        ),
      );
    }
  }

  if (run.claim === "openai" && (usageKeys.includes("prompt_cache_hit_tokens") || usageKeys.includes("prompt_cache_miss_tokens"))) {
    evidence.push(
      makeEvidence(
        "usage-shape",
        "用量字段形状",
        "fail",
        -2,
        "声称 OpenAI 系模型，但用量字段出现 DeepSeek 风格的 prompt_cache_hit_tokens / prompt_cache_miss_tokens。",
      ),
    );
  }
  if (run.claim === "openai" && baseData?.system_fingerprint) {
    evidence.push(
      makeEvidence("fingerprint-field", "system_fingerprint", "pass", 0.5, `响应携带 system_fingerprint=${baseData.system_fingerprint}，符合 OpenAI 网关特征。`),
    );
  }

  const responseID = String(baseData?.id ?? "");
  if (/^msg_[0-9A-Za-z]{20,}$/.test(responseID)) {
    if (run.claim === "anthropic") {
      evidence.push(
        makeEvidence("resp-id", "响应 ID 形状", "pass", 0.5, `响应 id 为 Anthropic 风格的 ${responseID.slice(0, 24)}…，与声称一致。`),
      );
    } else {
      evidence.push(
        makeEvidence("resp-id", "响应 ID 形状", "warn", -1, `响应 id 为 Anthropic 风格的 ${responseID.slice(0, 24)}…，与声称的「${groupLabel(run.claim)}」不符（部分中转会重写 id，证据力有限）。`),
      );
    }
  } else if (/^chatcmpl-/.test(responseID) || /^resp_/.test(responseID)) {
    if (run.claim === "anthropic") {
      evidence.push(
        makeEvidence("resp-id", "响应 ID 形状", "warn", -1, `响应 id 为 OpenAI 风格的 ${responseID.slice(0, 24)}…，与 Claude 声称不符（部分中转会重写 id，证据力有限）。`),
      );
    } else if (run.claim === "openai") {
      evidence.push(
        makeEvidence("resp-id", "响应 ID 形状", "pass", 0.2, `响应 id 为 OpenAI 风格的 ${responseID.slice(0, 24)}…，与声称一致。`),
      );
    }
  }

  if (plan.claudeTip && !run.enginesEnabled?.veridrop) {
    evidence.push(
      makeEvidence(
        "engine-tip",
        "引擎建议",
        "info",
        0,
        "该模型声称 Claude 家族：思维签名验证（加密级）、身份一致性、行为签名、PDF 识别与长上下文真实性属于 Claude 协议套件的深度项，本地快检不覆盖——建议勾选 Veridrop 协议检测引擎执行。",
      ),
    );
  }

  return { evidence, samples, tokenizer, aborted: false };
}

async function runStructureProbes(run, evidence, samples) {
  const { channel, key, model } = run;
  const plan = run.plan ?? { tools: true, json: true, logprobs: true };

  if (plan.tools) {
    setStep("tools", "run");
    const toolResp = await chatRequest(
      run,
      model,
      {
        messages: [{ role: "user", content: "What time is it right now? Call the get_time tool to answer." }],
        tools: [
          {
            type: "function",
            function: {
              name: "get_time",
              description: "Return the current time.",
              parameters: { type: "object", properties: {}, required: [] },
            },
          },
        ],
        tool_choice: "auto",
        max_tokens: 64,
        temperature: 0,
      },
    );
    if (!toolResp.ok) {
      setStep("tools", "skip", transportErrorNote(toolResp));
      evidence.push(makeEvidence("tools", "函数调用", "na", 0, `探针失败：${transportErrorNote(toolResp)}`));
    } else if (toolResp.status >= 200 && toolResp.status < 300) {
      samples.tools = truncate(toolResp.rawBody, 900);
      const toolData = parseJSON(toolResp.body);
      const toolCalls = toolCallsOf(toolData);
      if (Array.isArray(toolCalls) && toolCalls.length > 0) {
        const call = toolCalls[0];
        const fnName = call?.function?.name ?? "";
        let argsValid = false;
        try {
          JSON.parse(call?.function?.arguments ?? "");
          argsValid = true;
        } catch {
          argsValid = false;
        }
        if (fnName === "get_time" && argsValid) {
          const field = run.apiFormat === "openai/responses" ? "function_call" : "工具调用";
          setStep("tools", "done", `规范返回 ${field}`);
          evidence.push(makeEvidence("tools", "函数调用", "pass", 1, `上游按相应协议规范返回了 ${field}（函数名与参数 JSON 均正确）。`));
        } else {
          setStep("tools", "done", "tool_calls 结构异常");
          evidence.push(
            makeEvidence("tools", "函数调用", "warn", -0.5, `上游返回了 tool_calls，但结构不规范（函数名「${fnName || "缺失"}」${argsValid ? "" : "、参数不是合法 JSON"}）——可能被中转层改写。`),
          );
        }
      } else {
        setStep("tools", "done", "未触发工具调用");
        evidence.push(makeEvidence("tools", "函数调用", "info", 0, "上游接受 tools 参数但模型未触发工具调用（模型自身行为差异，不能据此判定）。"));
      }
    } else {
      samples.tools = truncate(toolResp.rawBody, 900);
      setStep("tools", "done", `HTTP ${toolResp.status}`);
      evidence.push(makeEvidence("tools", "函数调用", "warn", -0.5, `上游拒绝了 tools 参数（HTTP ${toolResp.status}）——函数调用能力可能被剥离（部分模型本身不支持，证据力有限）。`));
    }
  } else {
    setStep("tools", "skip", "该模型类型不适用");
  }

  if (plan.json) {
    setStep("json", "run");
    const jsonResp = await chatRequest(
      run,
      model,
      {
        messages: [{ role: "user", content: 'Reply with exactly one JSON object: {"ok": true}. No other text.' }],
        response_format: { type: "json_object" },
        max_tokens: 32,
        temperature: 0,
      },
    );
    if (!jsonResp.ok) {
      setStep("json", "skip", transportErrorNote(jsonResp));
      evidence.push(makeEvidence("json", "结构化输出", "na", 0, `探针失败：${transportErrorNote(jsonResp)}`));
    } else if (jsonResp.status >= 200 && jsonResp.status < 300) {
      samples.json = truncate(jsonResp.rawBody, 800);
      const jsonText = contentOf(jsonResp.body)
        .trim()
        .replace(/^```(?:json)?\s*/i, "")
        .replace(/```\s*$/, "");
      let parsed = null;
      try {
        parsed = JSON.parse(jsonText);
      } catch {
        parsed = null;
      }
      if (parsed && typeof parsed === "object") {
        setStep("json", "done", "返回合法 JSON");
        evidence.push(makeEvidence("json", "结构化输出", "pass", 1, `JSON 模式下上游返回了合法 JSON（${JSON.stringify(parsed).slice(0, 60)}）。`));
      } else {
        setStep("json", "done", "未返回合法 JSON");
        evidence.push(makeEvidence("json", "结构化输出", "warn", -1, "上游接受了 response_format=json_object，但返回内容不是合法 JSON——结构化输出能力存疑或被中转层改写。"));
      }
    } else {
      samples.json = truncate(jsonResp.rawBody, 800);
      setStep("json", "done", `HTTP ${jsonResp.status}`);
      evidence.push(makeEvidence("json", "结构化输出", "warn", -0.5, `上游拒绝了 response_format 参数（HTTP ${jsonResp.status}）——结构化输出可能不被支持（部分模型本身不支持，证据力有限）。`));
    }
  } else {
    setStep("json", "skip", "该模型类型不适用");
  }

  if (!plan.logprobs) {
    setStep("logprobs", "skip", "该模型类型不适用");
  } else {
    setStep("logprobs", "run");
    const lp = await chatRequest(
      run,
      model,
      {
        messages: [{ role: "user", content: "Say OK" }],
        max_tokens: 2,
        temperature: 0,
        logprobs: true,
        top_logprobs: 2,
      },
    );
    if (!lp.ok) {
      setStep("logprobs", "skip", transportErrorNote(lp));
    } else if (lp.status >= 200 && lp.status < 300) {
      const data = parseJSON(lp.body);
      const hasLogprobs = data?.choices?.[0]?.logprobs !== undefined && data?.choices?.[0]?.logprobs !== null;
      samples.logprobs = truncate(lp.rawBody, 800);
      if (hasLogprobs) {
        setStep("logprobs", "done", "支持并返回 logprobs");
        evidence.push(makeEvidence("logprobs", "logprobs", run.claim === "openai" ? "pass" : "info", run.claim === "openai" ? 0.5 : 0, "上游支持 logprobs 并真实返回。"));
      } else {
        setStep("logprobs", "done", "接受参数但未返回 logprobs");
        evidence.push(makeEvidence("logprobs", "logprobs", "warn", run.claim === "openai" ? -0.5 : 0, "上游接受了 logprobs 参数，但没有返回 logprobs 数据（可能被中转层剥离）。"));
      }
    } else {
      samples.logprobs = truncate(lp.rawBody, 800);
      setStep("logprobs", "done", `HTTP ${lp.status}`);
      evidence.push(makeEvidence("logprobs", "logprobs", "info", 0, `上游拒绝 logprobs 参数（HTTP ${lp.status}），文案见样本。`));
    }
  }

  setStep("models", "skip", "仅检测所选模型的原生请求");
  evidence.push(makeEvidence("models", "模型列表", "na", 0, "模型目录检查不适用于每种原生协议，本次不另发目录请求。"));

  setStep("error", "run");
  const err = await chatRequest(
    run,
    `${run.model}-probe-invalid-zzz`,
    { messages: [{ role: "user", content: "ping" }], max_tokens: 4 },
  );
  if (!err.ok) {
    setStep("error", "skip", err.code === "INVALID_ARGUMENT" ? "该型号未配置，渠道已在本地拒绝请求" : transportErrorNote(err));
  } else {
    samples.error = truncate(`HTTP ${err.status}\n${err.rawBody}`, 900);
    const relayHints = [];
    const bodyLower = err.rawBody.toLowerCase();
    for (const hint of ["new-api", "one-api", "oaifree", "maintenance_mode", "channel not found", "无可用渠道", "没有可用渠道", "上游渠道"]) {
      if (bodyLower.includes(hint.toLowerCase())) relayHints.push(hint);
    }
    setStep("error", "done", `HTTP ${err.status}`);
    evidence.push(
      makeEvidence(
        "error",
        "错误文案",
        "info",
        0,
        relayHints.length
          ? `无效模型的报错中出现中转软件或服务特征：${relayHints.join("、")}（见样本）。`
          : `无效模型的报错文案已记录（HTTP ${err.status}），可用于人工比对中转软件特征。`,
      ),
    );
  }

  setStep("stream", "run");
  const streamPrompt = "Reply with exactly: OK";
  const stream = await chatRequest(
    run,
    model,
    { messages: [{ role: "user", content: streamPrompt }], max_tokens: 4, temperature: 0, stream: true },
  );
  if (!stream.ok) {
    setStep("stream", "skip", transportErrorNote(stream));
    evidence.push(makeEvidence("stream", "流式一致性", "na", 0, `探针失败：${transportErrorNote(stream)}`));
  } else if (stream.status >= 200 && stream.status < 300) {
    const text = stream.rawBody;
    const facts = [`原始协议：${stream.apiFormat}`];
    const terminal = stream.normalized;
    facts.push(`原始流由 AxonHub 解析: ${terminal ? "是" : "否"}`);
    facts.push(`data: 分片数: ${(text.match(/data:/g) ?? []).length}`);
    facts.push(`含注释心跳(: 开头行): ${/^: /m.test(text) ? "是" : "否"}`);
    facts.push(`分片含 usage: ${/"(usage)"\s*:/.test(text) ? "是" : "否"}`);
    const roleFirst = /"role"\s*:\s*"assistant"/.test(text);
    facts.push(`首个分片声明 role: ${roleFirst ? "是" : "否"}`);
    const streamText = collectStreamText(stream.body);
    samples.stream = truncate(`streamed text: ${JSON.stringify(streamText)}\n\n${text}`, 1400);

    // 一致性：同一提示的非流式回答与流式拼接文本对比。
    const plain = await chatRequest(
      run,
      model,
      { messages: [{ role: "user", content: streamPrompt }], max_tokens: 4, temperature: 0, stream: false },
    );
    if (!plain.ok || plain.status < 200 || plain.status >= 300) {
      setStep("stream", "done", `${terminal ? "标准 SSE" : "未收到终止事件"}；非流式对照失败`);
      evidence.push(makeEvidence("stream", "流式一致性", "info", 0, `${facts.join("；")}；非流式对照请求失败，无法比对内容一致性（见样本）。`));
    } else {
      const plainText = contentOf(plain.body).trim();
      samples.stream = truncate(`streamed text: ${JSON.stringify(streamText)}\nnon-stream text: ${JSON.stringify(plainText)}\n\n${text}`, 1400);
      if (streamText && plainText && streamText === plainText) {
        setStep("stream", "done", "流式与非流式一致");
        evidence.push(makeEvidence("stream", "流式一致性", "pass", 1, `流式拼接文本与非流式回答一致（「${plainText.slice(0, 30)}」）；${facts.join("；")}。`));
      } else if (!streamText) {
        setStep("stream", "done", "未能从流式响应提取文本");
        evidence.push(makeEvidence("stream", "流式一致性", "warn", -1, `流式响应不符合标准 SSE 结构，未能提取文本内容；${facts.join("；")}（见样本）。`));
      } else {
        setStep("stream", "done", "流式与非流式内容不一致");
        evidence.push(
          makeEvidence("stream", "流式一致性", "warn", -0.5, `流式拼接文本「${streamText.slice(0, 40)}」与非流式回答「${plainText.slice(0, 40)}」不一致（模型采样波动或中转改写，证据力有限）。`),
        );
      }
    }
  } else {
    samples.stream = truncate(stream.rawBody, 800);
    setStep("stream", "done", `HTTP ${stream.status}`);
    evidence.push(makeEvidence("stream", "流式一致性", "info", 0, `流式请求返回 HTTP ${stream.status}。`));
  }
}

// ---------------------------------------------------------------- dubias engine

function dubiasMatchesClaim(claim, result) {
  const wanted = GROUPS[claim]?.dubias ?? [];
  if (!wanted.length) return null;
  const hay = `${result?.model ?? ""} ${result?.family ?? ""} ${result?.family_name ?? ""}`.toLowerCase();
  return wanted.some((token) => hay.includes(token));
}

async function runDubias(run) {
  const svc = (state.config.dubiasURL || DEFAULT_DUBIAS_URL).replace(/\/+$/, "");
  const { key, model } = run;
  if (!key) {
    setStep("dubias", "fail", "无可用密钥");
    return { ran: false, note: "渠道没有可用密钥，无法调用 Dubias 引擎。" };
  }
  if (typeof axonhub.pollChannelProbe !== "function") {
    const note = "AxonHub 渠道异步检测接口尚未更新";
    setStep("dubias", "fail", note);
    return { ran: false, note };
  }
  setStep("dubias", "run", "生成采样题目…");
  const challengeResponse = await bridgeFetch(`${svc}/challenges`);
  const challenges = challengeResponse.ok && challengeResponse.status === 200 ? parseJSON(challengeResponse.body)?.challenges : null;
  if (!Array.isArray(challenges) || challenges.length !== 3 ||
      challenges.some(c => !c || typeof c.prompt !== "string" || !c.prompt || c.prompt.length > 4000 ||
        !Number.isSafeInteger(c.expected_count) || c.expected_count < 292 || c.expected_count > 332) ||
      new Set(challenges.map(c => c.expected_count)).size !== 3) {
    const note = "Dubias 引擎没有返回有效的采样题目，请更新引擎。";
    setStep("dubias", "fail", note);
    return { ran: false, note };
  }
  const outputs = [];
  let samplingError = null;
  for (let i = 0; i < challenges.length; i++) {
    const challenge = challenges[i];
    setStep("dubias", "run", `渠道采样 ${i + 1}/3 · ${run.apiFormat}`);
    const sample = await chatRequest(run, model, {
      messages: [{role: "user", content: challenge.prompt}], max_tokens: 8192, stream: false,
    }, true);
    if (run.accessDenied || sample.status === 401 || sample.status === 403) {
      const note = "上游拒绝访问，本次停止检测";
      setStep("dubias", "fail", note);
      return { ran: false, note };
    }
    if (!sample.ok || sample.status < 200 || sample.status >= 300 || sample.apiFormat !== run.apiFormat) {
      samplingError = !sample.ok ? (sample.code === "TIMEOUT" ? "渠道采样超时" : transportErrorNote(sample)) : sample.apiFormat !== run.apiFormat ? "渠道原生协议发生变化" : `渠道 HTTP ${sample.status}`;
      if (!sample.ok || sample.status === 429 || sample.apiFormat !== run.apiFormat) break;
      continue;
    }
    const content = collectStreamText(sample.body) || contentOf(sample.body);
    if (content) outputs.push({text: content.slice(0,16384), expected_count: challenge.expected_count});
  }
  if (!outputs.length) {
    const note = samplingError || "渠道没有返回可评分的数字样本";
    setStep("dubias", "fail", note);
    return { ran: false, note };
  }
  setStep("dubias", "run", `评分 ${outputs.length}/3 样本…`);
  const scored = await bridgeFetch(`${svc}/analyze`, {
    method: "POST", headers: {"Content-Type":"application/json"}, body: JSON.stringify({outputs}),
  });
  if (!scored.ok || scored.status !== 200) {
    const note = scored.ok ? `引擎返回 HTTP ${scored.status}` : transportErrorNote(scored);
    setStep("dubias", "fail", note);
    return {ran:false,note};
  }
  const result = parseJSON(scored.body) ?? {};
  if (!result.error && samplingError) result.error = samplingError;
  const analysis = result.analysis;

  const section = {
    ran: true,
    builtAt: result.built_at ?? null,
    error: result.error ?? null,
    samples: Array.isArray(result.samples) ? result.samples : [],
    analysis: analysis
      ? {
          decision: analysis.decision,
          prediction: analysis.prediction ?? "",
          prediction_name: analysis.prediction_name ?? "",
          probability: analysis.probability ?? null,
          results: (analysis.results ?? []).slice(0, 8).map((r) => ({
            model: r.model,
            display_name: r.display_name,
            family: r.family,
            family_name: r.family_name,
            score: r.score,
            probability: r.probability,
          })),
        }
      : null,
  };

  const sampleNote = section.samples.map((s) => `${s.count}/${s.expected_count}`).join(" ");
  if (!analysis) {
    setStep("dubias", "fail", result.error ?? "无结果");
    return section;
  }
  if (analysis.decision === "scored" || analysis.decision === "partial") {
    const top = analysis.results?.[0];
    const pct = analysis.probability !== null && analysis.probability !== undefined
      ? `（置信度 ${(analysis.probability * 100).toFixed(1)}%）`
      : "（部分样本，未校准）";
    setStep("dubias", "done", `${analysis.prediction_name || top?.display_name || "?"} ${pct}`);
  } else if (analysis.decision === "not_model") {
    setStep("dubias", "fail", "不像语言模型回答");
  } else {
    setStep("dubias", "skip", `不可评分（${sampleNote}）`);
  }
  return section;
}

function dubiasChip(section) {
  if (!section?.ran) {
    return { tone: "na", text: `Dubias：${section?.note ?? "未运行"}` };
  }
  const analysis = section.analysis;
  if (!analysis) return { tone: "na", text: `Dubias：无结果（${section.error ?? "未知原因"}）` };
  const top = analysis.results?.[0];
  if (analysis.decision === "not_model") {
    return { tone: "fail", text: "Dubias：不像语言模型回答" };
  }
  if (analysis.decision === "unscorable") {
    return { tone: "na", text: "Dubias：样本不足（需要 3 条有效回答）" };
  }
  const name = analysis.prediction_name || top?.display_name || analysis.prediction || "?";
  const pct = analysis.probability !== null && analysis.probability !== undefined
    ? ` ${(analysis.probability * 100).toFixed(1)}%`
    : "";
  const suffix = analysis.decision === "partial" ? "（部分样本）" : "";
  return { tone: "info", text: `Dubias：最接近 ${name}${pct}${suffix}` };
}

// ---------------------------------------------------------------- veridrop engine

async function runVeridrop(run) {
  const svc = (state.config.veridropURL || DEFAULT_VERIDROP_URL).replace(/\/+$/, "");
  if (!run.key || !run.apiFormat) {
    return { ran: false, note: "缺少可用渠道密钥或原生协议。" };
  }
  const post = async (path, data) => {
    const result = await bridgeFetch(`${svc}/api/axonhub/${path}`, {
      method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(data),
    });
    if (!result.ok || result.status !== 200) throw new Error(result.ok ? `引擎 HTTP ${result.status}` : transportErrorNote(result));
    const response = parseJSON(result.body);
    if (!response || typeof response !== "object") throw new Error("引擎响应无效");
    return response;
  };
  let job;
  let completed = false;
  try {
    setStep("veridrop", "run", `原生渠道检测 · ${run.apiFormat}`);
    const start = await post("start", {
      model: run.model, api_format: run.apiFormat, stream_policy: run.channel.policies?.stream || "unlimited",
    });
    job = start.job;
    if (typeof job !== "string" || job.length < 20 || job.length > 100) throw new Error("引擎未返回有效检测任务");
    const deadline = Date.now() + VERIDROP_TIMEOUT_MS;
    let lastID = 0;
    let reply;
    while (Date.now() < deadline) {
      const step = await post("step", {job, ...(reply ? {reply} : {})});
      reply = undefined;
      if (step.status === "done") {
        completed = true;
        const report = step.report;
        if (!report || report.api_format !== run.apiFormat || !Array.isArray(report.results)) throw new Error("引擎报告协议不匹配");
        setStep("veridrop", report.run_error ? "fail" : "done", report.run_error || reportVerdictText(report) || "已完成");
        return {ran: true, protocol: run.apiFormat, report: truncateReport(report)};
      }
      if (step.status === "running") {
        await sleep(VERIDROP_POLL_MS);
        continue;
      }
      const probe = step.probe;
      if (step.status !== "probe" || !Number.isSafeInteger(probe?.id) || probe.id <= lastID || probe.id > 48 ||
          !probe.body || typeof probe.body !== "object" || Array.isArray(probe.body) || JSON.stringify(probe.body).length > 80000) {
        throw new Error("引擎返回异常检测步骤");
      }
      lastID = probe.id;
      const {model: ignored, ...payload} = probe.body;
      setStep("veridrop", "run", `第 ${lastID} 项 · ${run.apiFormat}`);
      const sample = await chatRequest(run, run.model, payload, true);
      if (run.accessDenied || sample.status === 401 || sample.status === 403 || sample.status === 429) {
        const note = sample.status === 429 ? "上游限流，本次停止检测" : "上游拒绝访问，本次停止检测";
        setStep("veridrop", "fail", note);
        return {ran: false, note};
      }
      if (!sample.ok || sample.apiFormat !== run.apiFormat) {
        const note = sample.ok ? "渠道原生协议发生变化，本次停止检测" : transportErrorNote(sample);
        setStep("veridrop", "fail", note);
        return {ran: false, note};
      }
      // Keep evidence intact or omit it; never send a clipped JSON object.
      const bounded = text => typeof text === "string" && text.length <= 65000 ? text : "";
      const success = sample.status >= 200 && sample.status < 300;
      const safeHeaderNames = new Set(["date", "server", "x-request-id", "request-id", "openai-request-id", "openai-processing-ms", "openai-version", "openai-model", "cf-ray", "retry-after"]);
      const headers = Object.fromEntries(Object.entries(sample.headers ?? {}).filter(([name, value]) => safeHeaderNames.has(name.toLowerCase()) && typeof value === "string" && value.length <= 400));
      reply = {id: lastID, status: sample.status, api_format: sample.apiFormat,
        raw: success ? bounded(sample.rawBody) : "", normalized: success ? bounded(sample.body) : "", headers,
        latency_ms: Math.min(180000, Math.max(0, Math.round(sample.latency || 0)))};
    }
    throw new Error("Veridrop 检测超时");
  } catch (error) {
    const note = String(error?.message ?? error);
    setStep("veridrop", "fail", note);
    return {ran: false, note};
  } finally {
    if (job && !completed) {
      try { await post("step", {job, cancel:true}); } catch { /* job expiry handles disconnected clients */ }
    }
  }
}

function truncateReport(report) {
  // 报告整体可能很大：保留结构，仅对超长字符串字段截断。
  const walk = (value, depth) => {
    if (depth > 6) return "…";
    if (typeof value === "string") return value.length > 800 ? truncate(value, 800) : value;
    if (Array.isArray(value)) return value.slice(0, 60).map((item) => walk(item, depth + 1));
    if (value && typeof value === "object") {
      const out = {};
      for (const [key, item] of Object.entries(value)) out[key] = walk(item, depth + 1);
      return out;
    }
    return value;
  };
  return walk(report, 0);
}

function reportVerdictText(report) {
  const raw = [report?.verdict, report?.verdict_label, report?.grade, report?.summary?.verdict, report?.result?.verdict]
    .find((value) => typeof value === "string" && value.trim());
  if (raw) {
    const mapped = {
      passed: "通过",
      pass: "通过",
      failed: "未通过",
      fail: "未通过",
      marginal: "边缘（部分项未达标）",
      critical: "严重问题",
      warning: "存疑",
      warn: "存疑",
      mixed: "部分通过",
      unknown: "无法判定",
    }[raw.trim().toLowerCase()];
    return mapped ?? raw.trim();
  }
  const score = report?.score ?? report?.total_score ?? report?.summary?.score;
  if (typeof score === "number") return `得分 ${score}`;
  return "";
}

function reportScore(report) {
  const candidates = [report?.score, report?.total_score, report?.trust_score, report?.summary?.score];
  for (const value of candidates) {
    if (typeof value === "number" && Number.isFinite(value)) return value;
  }
  return null;
}

function reportChecks(report) {
  // 已知形状：Veridrop 用 results；其它引擎可能用 checks / items / detectors。
  const lists = [report?.checks, report?.items, report?.detectors, report?.results, report?.summary?.checks];
  for (const list of lists) {
    if (Array.isArray(list) && list.length) return list;
  }
  return [];
}

function checkStatusOf(check) {
  const raw = String(check?.status ?? check?.result ?? check?.outcome ?? "").toLowerCase();
  if (["pass", "passed", "ok", "good", "true"].includes(raw)) return "pass";
  if (["fail", "failed", "error", "bad", "false"].includes(raw)) return "fail";
  if (["warn", "warning", "partial", "suspect"].includes(raw)) return "warn";
  if (["skip", "skipped", "not_run", "n/a", "unavailable"].includes(raw)) return "info";
  if (check?.passed === true) return "pass";
  if (check?.passed === false) return "fail";
  return "info"; // 没有显式状态时不从分数推断通过/不通过
}

function veridropChip(section) {
  if (!section?.ran) {
    return { tone: "na", text: `Veridrop：${section?.note ?? "未运行"}` };
  }
  const report = section.report ?? {};
  const raw = String(report.verdict ?? "").toLowerCase();
  const verdict = reportVerdictText(report);
  const score = reportScore(report);
  const scoreText = score !== null ? ` ${Number(score).toFixed(1)}` : "";
  const failCount = reportChecks(report).filter((c) => checkStatusOf(c) === "fail").length;
  const tone = ["failed", "fail", "critical"].includes(raw)
    ? "fail"
    : ["passed", "pass"].includes(raw)
      ? "pass"
      : ["marginal", "warning", "warn"].includes(raw)
        ? "warn"
        : "info";
  return { tone, text: `Veridrop：${verdict || "已完成"}${scoreText}${failCount > 0 ? ` · ${failCount} 项未通过` : ""}` };
}

// ---------------------------------------------------------------- verdict

function computeVerdict(evidence) {
  const total = evidence.reduce((sum, item) => sum + (item.weight ?? 0), 0);
  let code;
  if (evidence.every((item) => item.status === "na")) code = "unknown";
  else if (total >= 3) code = "high";
  else if (total >= 1.5) code = "ok";
  else if (total > -2) code = "unknown";
  else if (total > -4) code = "suspect";
  else code = "mismatch";
  const labels = {
    high: "与声称高度一致",
    ok: "大致符合",
    unknown: "证据不足，无法判定",
    suspect: "疑似不符",
    mismatch: "明显不符",
  };
  return { code, label: labels[code], total };
}

// ---------------------------------------------------------------- render

function statusLabel(status) {
  return { pass: "支持", warn: "存疑", fail: "不符", info: "记录", na: "不可用" }[status] ?? status;
}

function renderEngineChips(report) {
  const box = $("#engine-chips");
  box.innerHTML = "";
  const chips = [];
  if (report.engines?.local) {
    const code = report.engines.local.verdict?.code;
    const tone = { high: "pass", ok: "pass", unknown: "na", suspect: "warn", mismatch: "fail" }[code] ?? "na";
    chips.push({ tone, text: `本地快检：${report.engines.local.verdict?.label ?? "已完成"}` });
  } else if (report.engines && "local" in report.engines) {
    chips.push({ tone: "na", text: `本地快检：${report.engines.local.note ?? "未运行"}` });
  }
  if (report.engines?.dubias) chips.push(dubiasChip(report.engines.dubias));
  if (report.engines?.veridrop) chips.push(veridropChip(report.engines.veridrop));
  for (const chip of chips) {
    const el = document.createElement("span");
    el.className = "engine-chip";
    el.dataset.tone = chip.tone;
    el.textContent = chip.text;
    box.append(el);
  }
}

function renderReport(report, { historical = false } = {}) {
  $("#report-card").classList.remove("hidden");
  $("#report-title").textContent = historical ? "历史报告" : "探测报告";
  const verdict = report.verdict;
  const box = $("#verdict");
  box.dataset.verdict = verdict.code;
  $("#verdict-badge").textContent = verdict.label;
  $("#verdict-summary").textContent = `${report.channel.name} · ${report.model.actual} · 声称：${report.claim.label} · ${fmtTime(report.at)}`;

  renderEngineChips(report);

  const list = $("#evidence-list");
  list.innerHTML = "";
  const evidence = report.engines?.local?.evidence ?? [];
  const categories = new Map();
  for (const item of evidence) {
    const category = EVIDENCE_CATEGORIES[item.id] ?? "authenticity";
    if (!categories.has(category)) categories.set(category, []);
    categories.get(category).push(item);
  }
  for (const [category, items] of categories) {
    const header = document.createElement("li");
    header.className = "evidence-group";
    const passed = items.filter((item) => item.status === "pass").length;
    const failed = items.filter((item) => item.status === "fail").length;
    const bits = [`${passed} 项通过`];
    if (failed) bits.push(`${failed} 项未通过`);
    header.innerHTML = `<span>${esc(EVIDENCE_CATEGORY_LABELS[category] ?? category)}</span><span class="count">${esc(bits.join(" · "))}</span>`;
    list.append(header);
    for (const item of items) {
      const li = document.createElement("li");
      li.innerHTML = `
      <div class="head"><span class="pill" data-status="${esc(item.status)}">${esc(statusLabel(item.status))}</span><strong>${esc(item.title)}</strong></div>
      <p>${esc(item.summary)}</p>
      ${item.detail ? `<pre class="mono">${esc(item.detail)}</pre>` : ""}`;
      list.append(li);
    }
  }

  // tokenizer table
  const tokenizerBlock = $("#tokenizer-block");
  const localTokenizer = report.engines?.local?.tokenizer;
  if (tokenizerBlock) {
    tokenizerBlock.innerHTML = "";
    if (localTokenizer?.scores?.length) {
      const observed = DATASET.probes.map((p) => localTokenizer.deltas[p.key] ?? "n/a");
      const rows = localTokenizer.scores
        .map((score) => {
          const family = DATASET.families.find((f) => f.id === score.id);
          const best = score.id === localTokenizer.scores[0].id;
          return `<tr data-best="${best}"><td>${esc(score.label)}</td><td class="num">${family ? family.expected.join(" / ") : ""}</td><td class="num">${score.distance ?? "n/a"}</td></tr>`;
        })
        .join("");
      tokenizerBlock.innerHTML = `
        <h2 style="margin-top:18px">分词器比对</h2>
        <p class="status-line">实测计数差值：<span class="mono">[${observed.join(", ")}]</span>（S1 / S2 / S3）</p>
        <table class="tokens">
          <thead><tr><th>词表家族</th><th class="num">期望差值</th><th class="num">L1 距离</th></tr></thead>
          <tbody>${rows}</tbody>
        </table>`;
    }
  }

  // dubias block
  const dubiasBlock = $("#dubias-block");
  dubiasBlock.innerHTML = "";
  const dubias = report.engines?.dubias;
  if (dubias) {
    const el = document.createElement("div");
    el.className = "engine-section";
    let html = `<h2>Dubias 数字指纹 <span class="pill" data-status="${dubias.ran && dubias.analysis ? "info" : "na"}">${dubias.ran ? "已运行" : "未运行"}</span></h2>`;
    if (!dubias.ran) {
      html += `<p class="status-line">${esc(dubias.note ?? "未运行")}</p>`;
    } else if (!dubias.analysis) {
      html += `<p class="status-line">引擎没有给出排名：${esc(dubias.error ?? "未知原因")}</p>`;
    } else {
      const a = dubias.analysis;
      if (a.decision === "not_model") {
        html += `<p>相邻数字的变化方式与参考库中的语言模型回答不同——常见于程序生成、排序或打乱顺序的数字。未生成排名。</p>`;
      } else if (a.decision === "unscorable") {
        html += `<p>有效回答不足（需要 3 条完整回答），未生成排名。</p>`;
      } else {
        const topRows = a.results
          .map((r, i) => {
            const pct = r.probability !== null && r.probability !== undefined ? `${(r.probability * 100).toFixed(1)}%` : "—";
            return `<tr data-best="${i === 0}"><td>${esc(r.display_name || r.model)}</td><td>${esc(r.family_name || r.family || "")}</td><td class="num">${(r.score ?? 0).toFixed(3)}</td><td class="num">${pct}</td></tr>`;
          })
          .join("");
        const pct = a.probability !== null && a.probability !== undefined ? `，闭集置信度 ${(a.probability * 100).toFixed(1)}%` : "（部分样本，未校准）";
        html += `<p>库内最接近：<strong>${esc(a.prediction_name || a.prediction || "?")}</strong>${pct}。排名为参考库内闭集排序，不是身份证明。</p>`;
        html += `<table class="tokens">
          <thead><tr><th>候选模型</th><th>家族</th><th class="num">排名分</th><th class="num">置信度</th></tr></thead>
          <tbody>${topRows}</tbody></table>`;
      }
      const sampleLine = (dubias.samples ?? []).map((s) => `${s.count}/${s.expected_count}（${s.state}）`).join("；");
      if (sampleLine) html += `<p class="status-line">采样：${esc(sampleLine)}</p>`;
      if (dubias.builtAt) html += `<p class="status-line mono">参考库构建时间：${esc(dubias.builtAt)}</p>`;
    }
    el.innerHTML = html;
    dubiasBlock.append(el);
  }

  // veridrop block
  const veridropBlock = $("#veridrop-block");
  veridropBlock.innerHTML = "";
  const veridrop = report.engines?.veridrop;
  if (veridrop) {
    const el = document.createElement("div");
    el.className = "engine-section";
    let html = `<h2>Veridrop 协议检测 <span class="pill" data-status="${veridrop.ran ? "info" : "na"}">${veridrop.ran ? "已运行" : "未运行"}</span></h2>`;
    if (!veridrop.ran) {
      html += `<p class="status-line">${esc(veridrop.note ?? "未运行")}</p>`;
    } else {
      const r = veridrop.report ?? {};
      const verdict = reportVerdictText(r);
      const score = reportScore(r);
      const tier = r.tier_title ? `${esc(r.tier_title)}` : "";
      html += `<p>判定：<strong>${esc(verdict || "已完成")}</strong>${score !== null ? ` · ${r.score_scope === "applicable_checks" ? "适用项得分" : "总分"} ${Number(score).toFixed(1)}` : ""}${tier ? ` · 验证层级：${tier}` : ""}（协议 ${esc(veridrop.protocol)}）</p>`;
      if (r.tier_message) html += `<p class="status-line">${esc(r.tier_message)}</p>`;
      if (r.run_error) html += `<p class="status-line">运行错误：${esc(r.run_error)}</p>`;
      if (r.self_reported_identity) {
        html += `<p class="status-line">模型自述：${esc(truncate(r.self_reported_identity, 300))}</p>`;
      }
      const checks = reportChecks(r);
      if (checks.length) {
        const rows = checks
          .slice(0, 30)
          .map((c) => {
            const name = c?.display_name ?? c?.name ?? c?.title ?? c?.id ?? "检查项";
            const status = checkStatusOf(c);
            const rawDetail = c?.detail ?? c?.message ?? c?.reason ?? c?.error ?? c?.details?.skip_reason ?? "";
            const weight = typeof c?.weight === "number" ? `权重 ${c.weight}` : "";
            const detail = [rawDetail, weight].filter(Boolean).join(" · ");
            return `<tr><td><span class="pill" data-status="${status}">${esc({ pass: "通过", warn: "存疑", fail: "未通过", info: "记录" }[status] ?? status)}</span></td><td>${esc(name)}</td><td>${esc(truncate(detail, 220))}</td></tr>`;
          })
          .join("");
        html += `<table class="tokens"><thead><tr><th></th><th>检查项</th><th>说明</th></tr></thead><tbody>${rows}</tbody></table>`;
      }
      html += `<details><summary>完整报告 JSON</summary><pre class="mono">${esc(JSON.stringify(r, null, 2))}</pre></details>`;
    }
    el.innerHTML = html;
    veridropBlock.append(el);
  }

  // samples
  const samplesBox = $("#samples");
  samplesBox.innerHTML = "";
  const localSamples = report.engines?.local?.samples ?? {};
  const sampleEntries = [
    ["模型自述", localSamples.identity],
    ["基线响应", localSamples.response],
    ["计数命中详情", localSamples.tokenizer],
    ["logprobs 响应", localSamples.logprobs],
    ["/models 列表", localSamples.models],
    ["错误文案", localSamples.error],
    ["流式响应", localSamples.stream],
    ["响应结构", localSamples.structure],
  ].filter(([, value]) => value);
  for (const [title, value] of sampleEntries) {
    const details = document.createElement("details");
    details.innerHTML = `<summary>${esc(title)}</summary><pre class="mono">${esc(value)}</pre>`;
    samplesBox.append(details);
  }

  state.report = report;
}

// ---------------------------------------------------------------- history

async function saveReport(report) {
  const key = `r.${report.at.replaceAll(/[-:]/g, "").slice(0, 15)}.${report.channel.id.replace("gid://axonhub/Channel/", "")}.${report.model.actual.replaceAll(/[^A-Za-z0-9_.:-]/g, "-").slice(0, 60)}`;
  try {
    await gql(
      `mutation Save($key: String!, $value: String!) {
        setPluginKV(namespace: "${KV_NAMESPACE}", key: $key, value: $value) { key }
      }`,
      { key, value: JSON.stringify(report) },
    );
  } catch (error) {
    $("#run-status").textContent = `报告保存失败：${error.message}`;
  }
}

async function loadHistory() {
  try {
    const data = await gql(`query History {
      pluginKVList(namespace: "${KV_NAMESPACE}", prefix: "r.", first: 50) {
        entries { key value updatedAt }
      }
    }`);
    const entries = (data.pluginKVList?.entries ?? []).slice().reverse();
    const list = $("#history-list");
    list.innerHTML = "";
    $("#history-empty").classList.toggle("hidden", entries.length > 0);
    for (const entry of entries) {
      let report;
      try {
        report = JSON.parse(entry.value);
      } catch {
        continue;
      }
      if (!report?.verdict) continue;
      const li = document.createElement("li");
      const engineBits = [];
      if (report.engines?.dubias?.ran && report.engines.dubias.analysis) {
        const a = report.engines.dubias.analysis;
        engineBits.push(`Dubias ${a.decision === "scored" || a.decision === "partial" ? (a.prediction_name || a.prediction) : a.decision}`);
      }
      if (report.engines?.veridrop?.ran) engineBits.push(`Veridrop ${reportVerdictText(report.engines.veridrop.report) || "done"}`);
      li.innerHTML = `<span class="when">${esc(fmtTime(report.at))}</span><span class="who">${esc(report.channel.name)} · ${esc(report.model.actual)}${engineBits.length ? ` · ${esc(engineBits.join(" · "))}` : ""}</span><span class="pill" data-status="${verdictPill(report.verdict.code)}">${esc(report.verdict.label)}</span>`;
      li.addEventListener("click", () => renderReport(report, { historical: true }));
      list.append(li);
    }
  } catch (error) {
    $("#history-empty").textContent = `历史记录加载失败：${error.message}`;
  }
}

function verdictPill(code) {
  return { high: "pass", ok: "info", unknown: "na", suspect: "warn", mismatch: "fail" }[code] ?? "na";
}

// ---------------------------------------------------------------- run

async function run() {
  if (state.running) return;
  const channel = currentChannel();
  const typedModel = combos["model-combo"].getValue().trim();
  if (!channel || !state.entries.has(typedModel)) {
    $("#run-status").textContent = "请先选择渠道及该渠道已配置的模型。";
    return;
  }
  const enginesEnabled = {
    local: $("#engine-local").checked,
    dubias: $("#engine-dubias").checked,
    veridrop: $("#engine-veridrop").checked,
  };
  if (!enginesEnabled.local && !enginesEnabled.dubias && !enginesEnabled.veridrop) {
    $("#run-status").textContent = "请至少选择一个检测引擎。";
    return;
  }
  const model = resolveActualModel(typedModel);
  const claim = pickClaim(model);
  const plan = localProbePlan(claim);
  state.running = true;
  $("#run-button").disabled = true;
  $("#run-status").textContent = "探测进行中，请勿关闭页面…";
  $("#report-card").classList.add("hidden");
  $("#progress-card").classList.remove("hidden");
  buildSteps(plan);

  const creds = resolveCredentials(channel);
  const runCtx = {
    channel,
    key: creds.key,
    keyOrigin: creds.origin,
    model,
    requestModel: state.entries.get(typedModel)?.requestModel || typedModel,
    claim,
    plan,
    enginesEnabled,
    tokenizerProbe: $("#chk-tokenizer").checked,
    structureProbe: $("#chk-structure").checked,
  };

  setStep("channel", "done", `${channel.type} · 密钥来源：${creds.origin}`);
  const startedAt = new Date().toISOString();
  const engines = {};
  let accessDenied = false;

  // 1) local
  if (enginesEnabled.local) {
    const { evidence, samples, tokenizer, aborted, accessDenied: denied } = await runLocal(runCtx);
    accessDenied = denied === true || runCtx.accessDenied === true;
    if (aborted) {
      for (const step of LOCAL_STEPS.slice(2)) setStep(step.id, "skip", "连通性基线未通过");
    }
    const verdict = accessDenied ? { code: "unknown", label: "上游拒绝访问，检测未完成", total: 0 } : computeVerdict(evidence);
    engines.local = {
      ran: true,
      aborted,
      verdict,
      tokenizer: tokenizer ? { deltas: tokenizer.deltas, scores: tokenizer.scores } : null,
      evidence: evidence.map((item) => ({
        id: item.id,
        title: item.title,
        status: item.status,
        weight: item.weight,
        summary: truncate(item.summary, 800),
        detail: truncate(item.detail, 1500),
      })),
      samples: Object.fromEntries(Object.entries(samples).map(([k, v]) => [k, truncate(v, 1600)])),
    };
  }

  // Each engine uses the already verified native protocol; failed baselines never trigger another route.
  let baselineFailed = enginesEnabled.local && engines.local?.aborted;
  if (!enginesEnabled.local && (enginesEnabled.dubias || enginesEnabled.veridrop)) {
    setStep("baseline", "run");
    const baseline = await chatRequest(runCtx, model, {
      messages: [{role:"user",content:BASELINE_TEXT}], max_tokens:8, temperature:0,
    });
    accessDenied = runCtx.accessDenied === true;
    baselineFailed = !baseline.ok || baseline.status < 200 || baseline.status >= 300 || !baseline.normalized;
    if (baselineFailed) setStep("baseline","fail",accessDenied ? "上游拒绝访问" : baseline.ok ? `HTTP ${baseline.status}` : transportErrorNote(baseline));
    else {
      runCtx.apiFormat = baseline.apiFormat;
      setStep("baseline","done",`HTTP 200 · ${baseline.apiFormat}`);
    }
  }
  const unavailableEngine = accessDenied
    ? "上游拒绝访问，本次停止检测"
    : baselineFailed ? "连通性基线未通过，本次停止检测"
    : "";
  if (enginesEnabled.dubias && unavailableEngine) {
    setStep("dubias", "skip", unavailableEngine);
    engines.dubias = { ran: false, note: unavailableEngine };
  } else if (enginesEnabled.dubias) {
    try {
      engines.dubias = await runDubias(runCtx);
    } catch (error) {
      setStep("dubias", "fail", String(error?.message ?? error));
      engines.dubias = { ran: false, note: `Dubias 引擎异常：${String(error?.message ?? error)}` };
    }
  }

  const unavailableVeridrop = runCtx.accessDenied ? "上游拒绝访问，本次停止检测" : unavailableEngine;
  if (enginesEnabled.veridrop && unavailableVeridrop) {
    setStep("veridrop", "skip", unavailableVeridrop);
    engines.veridrop = { ran: false, note: unavailableVeridrop };
  } else if (enginesEnabled.veridrop) {
    try {
      engines.veridrop = await runVeridrop(runCtx);
    } catch (error) {
      setStep("veridrop", "fail", String(error?.message ?? error));
      engines.veridrop = { ran: false, note: `Veridrop 引擎异常：${String(error?.message ?? error)}` };
    }
  }

  // overall verdict: prefer the local engine, fall back to server engines.
  let verdict;
  if (enginesEnabled.local) {
    verdict = engines.local.verdict;
  } else {
    const tones = [];
    const d = engines.dubias;
    if (d?.ran && d.analysis) {
      const match = dubiasMatchesClaim(runCtx.claim, d.analysis.results?.[0]);
      if (d.analysis.decision === "not_model") tones.push({ code: "mismatch", label: "明显不符" });
      else if (match === false) tones.push({ code: "suspect", label: "疑似不符" });
      else if (d.analysis.decision === "scored") tones.push({ code: "ok", label: "大致符合" });
    }
    const v = engines.veridrop;
    if (v?.ran) {
      const failCount = reportChecks(v.report ?? {}).filter((c) => checkStatusOf(c) === "fail").length;
      tones.push(failCount > 0 ? { code: "suspect", label: "疑似不符" } : { code: "unknown", label: "证据不足，无法判定" });
    }
    verdict = tones.find((t) => t.code === "mismatch") ?? tones.find((t) => t.code === "suspect") ?? tones.find((t) => t.code === "ok") ?? tones[0] ?? { code: "unknown", label: "证据不足，无法判定", total: 0 };
  }

  const report = {
    v: 2,
    at: startedAt,
    channel: { id: channel.id, name: channel.name, type: channel.type, baseURL: channel.baseURL },
    model: { request: typedModel, actual: model },
    claim: { group: runCtx.claim, label: groupLabel(runCtx.claim) },
    verdict,
    engines,
  };

  renderReport(report);
  await saveReport(report);
  await loadHistory();

  $("#run-status").textContent = "探测完成。";
  state.running = false;
  $("#run-button").disabled = false;
}

// ---------------------------------------------------------------- copy

function buildCopyText(report) {
  const lines = [
    `# 渠道指纹检测报告`,
    `- 时间：${fmtTime(report.at)}`,
    `- 渠道：${report.channel.name}（${report.channel.baseURL}）`,
    `- 模型：${report.model.actual}`,
    `- 声称家族：${report.claim.label}`,
    `- 综合判定：${report.verdict.label}`,
    "",
  ];
  const local = report.engines?.local;
  if (local?.ran) {
    lines.push(`## 本地快检（${local.verdict?.label ?? ""}）`);
    const categories = new Map();
    for (const item of local.evidence ?? []) {
      const category = EVIDENCE_CATEGORIES[item.id] ?? "authenticity";
      if (!categories.has(category)) categories.set(category, []);
      categories.get(category).push(item);
    }
    for (const [category, items] of categories) {
      lines.push(`### ${EVIDENCE_CATEGORY_LABELS[category] ?? category}`);
      for (const item of items) {
        lines.push(`- [${statusLabel(item.status)}] ${item.title}：${item.summary}`);
      }
    }
    lines.push("");
  }
  const dubias = report.engines?.dubias;
  if (dubias?.ran && dubias.analysis) {
    const a = dubias.analysis;
    lines.push(`## Dubias 数字指纹`);
    if (a.decision === "scored" || a.decision === "partial") {
      const pct = a.probability !== null && a.probability !== undefined ? `（置信度 ${(a.probability * 100).toFixed(1)}%）` : "（部分样本）";
      lines.push(`- 库内最接近：${a.prediction_name || a.prediction}${pct}`);
      for (const r of a.results.slice(0, 5)) {
        lines.push(`  - ${r.display_name || r.model}（${r.family_name || r.family || ""}） 分数 ${(r.score ?? 0).toFixed(3)}`);
      }
    } else {
      lines.push(`- 结果：${a.decision}`);
    }
    lines.push("");
  } else if (dubias) {
    lines.push(`## Dubias 数字指纹`, `- ${dubias.note ?? "未运行"}`, "");
  }
  const veridrop = report.engines?.veridrop;
  if (veridrop?.ran) {
    lines.push(`## Veridrop 协议检测`);
    lines.push(`- 判定：${reportVerdictText(veridrop.report ?? {}) || "已完成"}`);
    for (const c of reportChecks(veridrop.report ?? {}).slice(0, 15)) {
      const name = c?.name ?? c?.title ?? c?.id ?? "检查项";
      lines.push(`  - [${checkStatusOf(c)}] ${name}`);
    }
    lines.push("");
  } else if (veridrop) {
    lines.push(`## Veridrop 协议检测`, `- ${veridrop.note ?? "未运行"}`, "");
  }
  return lines.join("\n");
}

async function copyReport() {
  if (!state.report) return;
  const text = buildCopyText(state.report);
  try {
    await navigator.clipboard.writeText(text);
    $("#copy-status").textContent = "已复制到剪贴板。";
  } catch {
    const area = document.createElement("textarea");
    area.value = text;
    document.body.append(area);
    area.select();
    try {
      document.execCommand("copy");
      $("#copy-status").textContent = "已复制到剪贴板。";
    } catch {
      $("#copy-status").textContent = "复制失败，请手动选择文本。";
    }
    area.remove();
  }
  setTimeout(() => ($("#copy-status").textContent = ""), 3000);
}

// ---------------------------------------------------------------- boot

async function boot() {
  if (!axonhub) {
    $("#run-status").textContent = "AxonHub 页面桥接未加载。";
    return;
  }
  try {
    const init = await axonhub.ready();
    state.config = init.config ?? {};
    state.context = init.context ?? {};
  } catch (error) {
    $("#run-status").textContent = `初始化失败：${error?.message ?? error}`;
    return;
  }

  if (state.config.tokenizerProbe !== undefined) $("#chk-tokenizer").checked = !!state.config.tokenizerProbe;
  if (state.config.structureProbe !== undefined) $("#chk-structure").checked = !!state.config.structureProbe;
  const dubiasURL = (state.config.dubiasURL || DEFAULT_DUBIAS_URL).replace(/\/+$/, "");
  const veridropURL = (state.config.veridropURL || DEFAULT_VERIDROP_URL).replace(/\/+$/, "");
  const endpoints = $("#engine-endpoints");
  if (endpoints) {
    endpoints.textContent = ` Dubias：${dubiasURL} · Veridrop：${veridropURL} · 地址可在「插件 → 已安装 → 渠道指纹检测 → 配置」里修改`;
  }

  combos["channel-combo"] = createCombobox({
    root: $("#channel-combo"),
    filterable: true,
    onChange: () => onChannelChange(),
  });
  combos["model-combo"] = createCombobox({
    root: $("#model-combo"),
    filterable: true,
    allowCustom: false,
    onChange: () => {
      updateModelHint();
      if (!state.running && currentChannel() && state.entries.has(combos["model-combo"].getValue())) {
        $("#run-status").textContent = "";
      }
    },
  });
  combos["key-combo"] = createCombobox({
    root: $("#key-combo"),
    filterable: false,
    onChange: (option) => onKeySelect(option),
  });
  combos["channel-combo"].setDisabled(true);
  combos["model-combo"].setDisabled(true);
  combos["key-combo"].setDisabled(true);
  $("#run-button").disabled = true;
  combos["model-combo"].setOptions([]);
  combos["key-combo"].setOptions([{ value: "", label: "请先选择渠道" }]);
  $("#run-button").addEventListener("click", () => run().catch((error) => {
    state.running = false;
    $("#run-button").disabled = false;
    $("#run-status").textContent = `探测失败：${error?.message ?? error}`;
  }));
  $("#copy-button").addEventListener("click", () => copyReport());

  const presetChannel = state.context?.channel;
  if (presetChannel) {
    $("#run-status").textContent = "正在读取渠道配置…";
    try {
      const ch = await loadChannel(presetChannel);
      if (ch) {
        mergeChannelOptions([ch]);
        combos["channel-combo"].setValue(ch.id, { silent: true });
        await onChannelChange(state.context?.model, ch);
      } else {
        $("#run-status").textContent = "此渠道不存在或无权访问，请重新选择。";
      }
    } catch (error) {
      $("#run-status").textContent = `渠道加载失败：${error.message}`;
    }
  }

  const channelHint = $("#channel-hint");
  const originalHint = channelHint.textContent;
  channelHint.textContent = presetChannel && currentChannel() ? "正在加载其余渠道…" : "正在加载渠道列表…";
  const channels = loadChannels().then(() => {
    channelHint.textContent = originalHint;
  }).catch((error) => {
    channelHint.textContent = `渠道列表加载不完整：${error.message}`;
  });
  await Promise.all([channels, loadHistory()]);
}

boot();
