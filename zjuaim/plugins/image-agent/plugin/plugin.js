// zjuaim.image-agent
//
// 把「自定义模型」绑定到一个带内嵌生图工具的 agent。
//
// 流程：
//   1. onRequest  命中自定义模型名 -> 改写到真实对话模型，注入系统提示词，并追加
//      generate_image / edit_image 工具（prompt / size / quality 由模型在工具调用里给出），
//      把 agent 写进 ctx.state。同时把历史里助手消息中的图片（markdown 链接）还原成
//      图片内容块挂到对应的 user 消息上，让对话模型真的看得见。
//   2. onResponse / onStreamChunk  模型发起工具调用时，用调用参数生图（或按原图改图），
//      把工具调用替换成 markdown 图片链接；普通对话原样透传（流式不缓冲）。
//
// 图片字节不经 JS，链接由宿主生成（/media/<token>，302 跳到存储对象）。
//
// 历史图片的挂载规则（同一张图在上下文里只出现一次）：
//   - 每张图挂到它之后的那条 user 消息上（也就是「针对这张图」的下一次请求）；
//   - 最新的一张图改挂到最后一条 user 消息上，中间纯文字的回合不带图；
//   - 更早的图保持在自己原本的 user 消息上，不重复出现。

const AGENT_NAMESPACE = "agents";
const TOOL_NAME = "generate_image";
const EDIT_TOOL_NAME = "edit_image";
const BUILTIN_IMAGE_SIZE = "1024x1024";
const BUILTIN_PROMPT = [
  "你是生图助手。",
  "- 用户想画新图时调用 generate_image；要在已有图片上修改（换颜色、改风格、加/减元素）时调用 edit_image。",
  "- 尽可能给出 size 和 quality：size 只填宽x高数字（竖版 1024x1536、横版 1536x1024、方图 1024x1024），",
  "  不要带「竖版」这类文字；用户要求高清、精细、可印刷时，quality 用 high，普通用 medium。",
  "- 其他情况正常对话，不要调用工具。",
  "- 调用工具后不要再重复描述图片内容。",
].join("\n");

export function onRequest(ctx, req) {
  const agent = resolveAgent(ctx, req && req.model);
  if (!agent) {
    return undefined;
  }

  const messages = Array.isArray(req.messages) ? req.messages.slice() : [];
  // Attach history images before the system prompt is unshifted: the helper works
  // on message indices.
  const currentImage = attachConversationImages(ctx, messages);

  const system = systemPromptFor(agent);
  messages.unshift({ role: "system", content: system });

  const tools = Array.isArray(req.tools) ? req.tools.slice() : [];
  if (!tools.some(isImageTool)) {
    tools.push(imageTool());
  }
  if (currentImage && !tools.some(isEditTool)) {
    tools.push(editTool());
  }

  ctx.state.agent = {
    imageModel: agent.imageModel,
    imageSize: agent.imageSize || "",
    storageId: agent.storageId || 0,
  };
  ctx.state.calls = {};
  ctx.state.currentImage = currentImage || "";
  ctx.state.knownImages = collectKnownImages(ctx, req);

  return Object.assign({}, req, { model: agent.chatModel, messages: messages, tools: tools });
}

export function onResponse(ctx, res) {
  const agent = agentFromState(ctx);
  if (!agent) {
    return undefined;
  }
  const choice = firstChoice(res);
  if (!choice || !choice.message) {
    return undefined;
  }
  const calls = toolCallsOf(choice.message.tool_calls);
  if (!calls.length) {
    return undefined;
  }
  const ours = calls.filter(isOurCall);
  if (!ours.length) {
    return undefined;
  }

  const rendered = ours.map((call) => runCall(ctx, agent, call)).filter(Boolean).join("\n\n");
  if (!rendered) {
    return undefined;
  }
  const foreign = calls.filter((call) => !isOurCall(call));
  const lead = contentText(choice.message.content);
  choice.message.content = lead ? lead + "\n\n" + rendered : rendered;
  // Tool calls the client declared are passed through untouched.
  choice.message.tool_calls = foreign.map(functionCall);
  if (!foreign.length) {
    choice.finish_reason = "stop";
  }
  return res;
}

export function onStreamChunk(ctx, chunk) {
  const agent = agentFromState(ctx);
  if (!agent) {
    return undefined;
  }
  const choice = firstChoice(chunk);
  if (!choice || !choice.delta) {
    return undefined;
  }
  const delta = choice.delta;

  let stripped = false;
  if (Array.isArray(delta.tool_calls) && delta.tool_calls.length) {
    accumulate(ctx, delta.tool_calls);
    delta.tool_calls = [];
    stripped = true;
  }

  const finish = typeof choice.finish_reason === "string" ? choice.finish_reason : "";
  if (!finish) {
    if (stripped && !hasVisibleContent(delta)) {
      return null; // tool-call delta only: hide it from the client
    }
    return stripped ? chunk : undefined;
  }

  if (finish === "tool_calls" || hasPendingCalls(ctx)) {
    const flushed = flushCalls(ctx, agent);
    const lead = contentText(delta.content);
    if (flushed.rendered) {
      delta.content = lead ? lead + "\n\n" + flushed.rendered : flushed.rendered;
    }
    if (flushed.foreign.length) {
      // Hand the client's own tool calls back so the client can run them.
      delta.tool_calls = flushed.foreign.map((call) => ({
        index: call.index,
        id: call.id,
        type: "function",
        function: { name: call.name, arguments: call.arguments },
      }));
      return chunk;
    }
    choice.finish_reason = "stop";
    return chunk;
  }

  return stripped ? chunk : undefined;
}

function flushCalls(ctx, agent) {
  const pending = pendingCalls(ctx);
  ctx.state.calls = {};
  if (!pending.length) {
    return { rendered: "", foreign: [] };
  }
  const ours = pending.filter(isOurCall);
  const foreign = pending.filter((call) => !isOurCall(call));
  const rendered = ours.map((call) => runCall(ctx, agent, call)).filter(Boolean).join("\n\n");
  return { rendered: rendered, foreign: foreign };
}

function runCall(ctx, agent, call) {
  if (!call) {
    return "";
  }
  if (call.name === TOOL_NAME) {
    return runGenerateCall(ctx, agent, call);
  }
  if (call.name === EDIT_TOOL_NAME) {
    return runEditCall(ctx, agent, call);
  }
  return "";
}

function parseArgs(call) {
  try {
    return JSON.parse(call.arguments || "{}") || {};
  } catch (err) {
    return { prompt: call.arguments || "" };
  }
}

function runGenerateCall(ctx, agent, call) {
  const args = parseArgs(call);
  const prompt = typeof args.prompt === "string" ? args.prompt.trim() : "";
  if (!prompt) {
    return "";
  }
  const options = imageOptions(agent, args, prompt);
  return generateAndRender(ctx, options);
}

function runEditCall(ctx, agent, call) {
  const args = parseArgs(call);
  const prompt = typeof args.prompt === "string" ? args.prompt.trim() : "";
  if (!prompt) {
    return "";
  }
  const source = resolveSourceImage(ctx, args.source);
  if (!source) {
    return "没有找到要修改的图片，先生成一张吧。";
  }
  const options = imageOptions(agent, args, prompt);
  options.image = source;
  return generateAndRender(ctx, options);
}

function imageOptions(agent, args, prompt) {
  const options = { model: agent.imageModel, prompt: prompt };
  const size = normalizeSize(typeof args.size === "string" ? args.size : "");
  const quality = normalizeQuality(typeof args.quality === "string" ? args.quality : "");
  const effectiveSize = size || agent.imageSize || BUILTIN_IMAGE_SIZE;
  if (effectiveSize) {
    options.size = effectiveSize;
  }
  if (quality) {
    options.quality = quality;
  }
  if (agent.storageId) {
    options.storageId = agent.storageId;
  }
  return options;
}

function generateAndRender(ctx, options) {
  let result;
  try {
    result = ctx.axonhub.images.generate(options);
  } catch (err) {
    ctx.log.warn("image generation failed", { message: errorMessage(err) });
    return "图片生成失败，请稍后重试。";
  }
  const items = result && result.items;
  if (!items || !items.length) {
    return "图片生成失败，请稍后重试。";
  }
  return markdownFor(ctx, items[0]);
}

// attachConversationImages rewrites history so the conversation model can see the
// images it produced: image links in assistant messages become image content
// blocks on user messages. Each image appears exactly once, and the newest image
// rides on the last user message (the request being made now).
function attachConversationImages(ctx, messages) {
  const groups = [];
  for (let i = 0; i < messages.length; i++) {
    const message = messages[i];
    if (!message || message.role !== "assistant") {
      continue;
    }
    const urls = imageURLsInMessage(ctx, message);
    if (urls.length) {
      groups.push({ index: i, urls: urls });
    }
  }
  if (!groups.length) {
    return "";
  }

  let lastUser = -1;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i] && messages[i].role === "user") {
      lastUser = i;
      break;
    }
  }
  if (lastUser < 0) {
    return "";
  }

  let current = "";
  for (let g = 0; g < groups.length; g++) {
    const group = groups[g];
    const newest = g === groups.length - 1;
    let target = -1;
    if (newest) {
      // The newest image belongs to the request being made right now.
      if (lastUser > group.index) {
        target = lastUser;
      }
    } else {
      for (let i = group.index + 1; i < messages.length; i++) {
        if (messages[i] && messages[i].role === "user") {
          target = i;
          break;
        }
      }
    }
    if (target < 0) {
      continue;
    }
    attachImages(messages[target], group.urls);
    if (newest) {
      current = group.urls[group.urls.length - 1] || "";
    }
  }
  return current;
}

function imageURLsInMessage(ctx, message) {
  const text = contentText(message.content);
  if (!text) {
    return [];
  }
  const out = [];
  const pattern = /!\[[^\]]*\]\(([^)\s]+)\)/g;
  let match;
  while ((match = pattern.exec(text)) !== null) {
    const url = mediaURL(ctx, match[1]);
    if (url && out.indexOf(url) < 0) {
      out.push(url);
    }
  }
  return out;
}

// mediaURL keeps only generated-image links (our /media/<token> path) and makes
// them absolute, so the upstream provider can fetch them.
function mediaURL(ctx, raw) {
  let url = String(raw || "").trim();
  if (!url || url.indexOf("/media/") < 0) {
    return "";
  }
  if (url.charAt(0) === "/") {
    const base = (ctx.config && ctx.config.publicBaseURL) || "";
    if (!base) {
      return "";
    }
    url = String(base).replace(/\/+$/, "") + url;
  }
  return url;
}

function attachImages(message, urls) {
  if (!urls.length) {
    return;
  }
  const parts = [];
  const existing = message.content;
  if (typeof existing === "string") {
    if (existing) {
      parts.push({ type: "text", text: existing });
    }
  } else if (Array.isArray(existing)) {
    for (let i = 0; i < existing.length; i++) {
      parts.push(existing[i]);
    }
  }
  for (let i = 0; i < urls.length; i++) {
    if (!hasImagePart(parts, urls[i])) {
      parts.push({ type: "image_url", image_url: { url: urls[i] } });
    }
  }
  message.content = parts;
}

function hasImagePart(parts, url) {
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (part && part.type === "image_url" && part.image_url && part.image_url.url === url) {
      return true;
    }
  }
  return false;
}

function collectKnownImages(ctx, req) {
  const out = [];
  const messages = Array.isArray(req && req.messages) ? req.messages : [];
  for (let i = 0; i < messages.length; i++) {
    const message = messages[i];
    if (!message) {
      continue;
    }
    const text = contentText(message.content);
    if (!text) {
      continue;
    }
    const pattern = /!\[[^\]]*\]\(([^)\s]+)\)/g;
    let match;
    while ((match = pattern.exec(text)) !== null) {
      const url = mediaURL(ctx, match[1]);
      if (url && out.indexOf(url) < 0) {
        out.push(url);
      }
    }
  }
  return out;
}

// resolveSourceImage picks the image an edit applies to: an explicit reference
// from the model wins, otherwise the current (newest) image is used.
function resolveSourceImage(ctx, raw) {
  const wanted = mediaTokenOf(ctx, raw);
  if (wanted) {
    const known = Array.isArray(ctx.state.knownImages) ? ctx.state.knownImages : [];
    for (let i = 0; i < known.length; i++) {
      if (mediaTokenOf(ctx, known[i]) === wanted) {
        return known[i];
      }
    }
    return "";
  }
  return ctx.state.currentImage || "";
}

function mediaTokenOf(ctx, raw) {
  const url = mediaURL(ctx, raw);
  if (!url) {
    return "";
  }
  const idx = url.indexOf("/media/");
  const rest = url.slice(idx + "/media/".length).split(/[?#]/)[0];
  return rest.replace(/\/+$/, "");
}

function markdownFor(ctx, item) {
  const url = item.url || absoluteLink(ctx, item.path);
  if (!url) {
    return "";
  }
  return "![](" + url + ")";
}

function absoluteLink(ctx, path) {
  if (!path) {
    return "";
  }
  const base = ctx.config && ctx.config.publicBaseURL;
  if (!base) {
    return "";
  }
  return String(base).replace(/\/+$/, "") + path;
}

// Models sometimes label the size ("竖版 1024x1536") or add a ratio hint; the
// image API only accepts 宽x高, so keep the first WxH pair and drop the rest.
function normalizeSize(raw) {
  const text = typeof raw === "string" ? raw.trim() : "";
  if (!text) {
    return "";
  }
  const match = text.match(/(\d{2,5})\s*[xX×*]\s*(\d{2,5})/);
  if (match) {
    return match[1] + "x" + match[2];
  }
  return text;
}

function normalizeQuality(raw) {
  const text = typeof raw === "string" ? raw.trim().toLowerCase() : "";
  if (!text) {
    return "";
  }
  if (text.startsWith("high") || text.includes("hd") || text.includes("高清") || text.includes("高质")) {
    return "high";
  }
  if (text.startsWith("low") || text.includes("draft") || text.includes("草稿")) {
    return "low";
  }
  if (text.startsWith("medium") || text.startsWith("mid") || text.includes("标准") || text.includes("普通")) {
    return "medium";
  }
  return "";
}

function imageTool() {
  return {
    type: "function",
    function: {
      name: TOOL_NAME,
      description:
        "根据文字描述画一张新图片并返回给用户。用户要求画图、生成图片、绘制插画时调用；修改已有图片用 edit_image。",
      parameters: {
        type: "object",
        properties: {
          prompt: { type: "string", description: "画面内容的详细描述，越具体越好" },
          size: {
            type: "string",
            description: "图片尺寸，只填宽x高，例如 1024x1536（竖版）、1536x1024（横版）、1024x1024（方图），不要带其它文字",
          },
          quality: { type: "string", description: "画质：要高清、精细时用 high，普通用 medium，草稿用 low" },
        },
        required: ["prompt"],
      },
    },
  };
}

function editTool() {
  return {
    type: "function",
    function: {
      name: EDIT_TOOL_NAME,
      description:
        "在当前图片的基础上做修改并返回新图片，会保留原图的主体和构图。用户要求调整、修改、换色、换风格、加/删元素时调用。",
      parameters: {
        type: "object",
        properties: {
          prompt: { type: "string", description: "要做的修改：保留什么、改成什么，越具体越好" },
          size: {
            type: "string",
            description: "图片尺寸，只填宽x高，例如 1024x1536（竖版）、1536x1024（横版）、1024x1024（方图），不要带其它文字",
          },
          quality: { type: "string", description: "画质：要高清、精细时用 high，普通用 medium，草稿用 low" },
          source: {
            type: "string",
            description: "要修改的原图链接；留空表示修改最近生成的那张图",
          },
        },
        required: ["prompt"],
      },
    },
  };
}

function isImageTool(tool) {
  return !!(tool && tool.type === "function" && tool.function && tool.function.name === TOOL_NAME);
}

function isEditTool(tool) {
  return !!(tool && tool.type === "function" && tool.function && tool.function.name === EDIT_TOOL_NAME);
}

function isOurCall(call) {
  return !!call && (call.name === TOOL_NAME || call.name === EDIT_TOOL_NAME);
}

function functionCall(call) {
  return {
    id: call.id,
    type: "function",
    function: { name: call.name, arguments: call.arguments },
  };
}

function systemPromptFor(agent) {
  if (agent.systemPrompt) {
    return agent.systemPrompt;
  }
  return BUILTIN_PROMPT;
}

function resolveAgent(ctx, model) {
  const name = typeof model === "string" ? model : "";
  if (!name) {
    return null;
  }
  const stored = readStoredAgent(ctx, name);
  if (stored) {
    return stored;
  }
  const config = ctx.config || {};
  if (config.model && config.model === name && config.chatModel && config.imageModel) {
    return {
      chatModel: config.chatModel,
      imageModel: config.imageModel,
      imageSize: config.imageSize || "",
      storageId: storageIdOf(config.storageId),
      systemPrompt: config.systemPrompt || "",
    };
  }
  return null;
}

function readStoredAgent(ctx, name) {
  let raw;
  try {
    raw = ctx.kv.get(name, { namespace: AGENT_NAMESPACE });
  } catch (err) {
    return null;
  }
  if (!raw) {
    return null;
  }
  let parsed;
  try {
    parsed = JSON.parse(raw);
  } catch (err) {
    return null;
  }
  if (!parsed || !parsed.chatModel || !parsed.imageModel) {
    return null;
  }
  parsed.storageId = storageIdOf(parsed.storageId);
  return parsed;
}

function storageIdOf(value) {
  const id = Number(value);
  if (!isFinite(id) || id < 1) {
    return 0;
  }
  return Math.floor(id);
}

// accumulate merges streamed tool-call fragments, keyed by the call index.
function accumulate(ctx, deltas) {
  if (!ctx.state.calls || typeof ctx.state.calls !== "object") {
    ctx.state.calls = {};
  }
  for (let i = 0; i < deltas.length; i++) {
    const delta = deltas[i];
    if (!delta) {
      continue;
    }
    const index = typeof delta.index === "number" ? delta.index : i;
    const key = String(index);
    const current = ctx.state.calls[key] || { index: index, id: "", name: "", arguments: "" };
    if (delta.id) {
      current.id = delta.id;
    }
    if (delta.function) {
      if (delta.function.name) {
        current.name = delta.function.name;
      }
      if (delta.function.arguments) {
        current.arguments += delta.function.arguments;
      }
    }
    ctx.state.calls[key] = current;
  }
}

function pendingCalls(ctx) {
  const calls = ctx.state && ctx.state.calls;
  if (!calls || typeof calls !== "object") {
    return [];
  }
  const keys = Object.keys(calls).sort();
  const out = [];
  for (let i = 0; i < keys.length; i++) {
    const call = calls[keys[i]];
    if (call && call.name) {
      out.push(call);
    }
  }
  return out;
}

function hasPendingCalls(ctx) {
  return pendingCalls(ctx).length > 0;
}

function toolCallsOf(value) {
  if (!Array.isArray(value)) {
    return [];
  }
  const out = [];
  for (let i = 0; i < value.length; i++) {
    const call = value[i];
    if (!call || !call.function) {
      continue;
    }
    out.push({ id: call.id || "", name: call.function.name || "", arguments: call.function.arguments || "" });
  }
  return out;
}

function agentFromState(ctx) {
  const agent = ctx.state && ctx.state.agent;
  if (!agent || !agent.imageModel) {
    return null;
  }
  return agent;
}

function firstChoice(payload) {
  if (!payload || !Array.isArray(payload.choices) || payload.choices.length === 0) {
    return null;
  }
  return payload.choices[0];
}

function hasVisibleContent(delta) {
  if (!delta) {
    return false;
  }
  if (contentText(delta.content)) {
    return true;
  }
  return typeof delta.reasoning_content === "string" && delta.reasoning_content !== "";
}

function contentText(content) {
  if (typeof content === "string") {
    return content;
  }
  if (Array.isArray(content)) {
    let out = "";
    for (let i = 0; i < content.length; i++) {
      const part = content[i];
      if (part && typeof part.text === "string") {
        out += part.text;
      }
    }
    return out;
  }
  return "";
}

function errorMessage(err) {
  if (err && err.message) {
    return String(err.message);
  }
  return String(err);
}
