// 生图助手页面：在插件 KV 的 agents 命名空间里维护自定义模型到 agent 的绑定。
// 页面不直接联网，数据读写都经宿主代理的插件 GraphQL。

const NAMESPACE = "agents";
const BUILTIN_IMAGE_SIZE = "1024x1024";

const el = {
  form: document.getElementById("form"),
  formTitle: document.getElementById("form-title"),
  model: document.getElementById("model"),
  chatModel: document.getElementById("chatModel"),
  imageModel: document.getElementById("imageModel"),
  imageSize: document.getElementById("imageSize"),
  storageId: document.getElementById("storageId"),
  storageHint: document.getElementById("storage-hint"),
  systemPrompt: document.getElementById("systemPrompt"),
  save: document.getElementById("save"),
  cancel: document.getElementById("cancel"),
  status: document.getElementById("status"),
  reload: document.getElementById("reload"),
  empty: document.getElementById("empty"),
  table: document.getElementById("table"),
  rows: document.getElementById("rows"),
};

let agents = [];
let editing = "";
let storages = [];

const MAP_QUERY = `query Agents($namespace: String) {
  pluginKVList(namespace: $namespace, first: 100) {
    entries { key value }
    nextCursor
  }
}`;

const STORAGE_QUERY = `query Storages {
  dataStorages(first: 100) {
    edges { node { id name type status } }
  }
}`;

const SET_MUTATION = `mutation SetAgent($namespace: String, $key: String!, $value: String!) {
  setPluginKV(namespace: $namespace, key: $key, value: $value) { key }
}`;

const DELETE_MUTATION = `mutation DeleteAgent($namespace: String, $key: String!) {
  deletePluginKV(namespace: $namespace, key: $key)
}`;

function setStatus(message, kind) {
  el.status.textContent = message || "";
  el.status.dataset.kind = kind || "";
}

async function graphql(query, variables, operationName) {
  const result = await window.axonhub.graphql(query, variables || {}, operationName ? { operationName } : undefined);
  if (result.errors && result.errors.length) {
    const first = result.errors[0];
    throw new Error(first.message || "请求失败");
  }
  return result.data;
}

async function load() {
  setStatus("加载中…");
  try {
    const data = await graphql(MAP_QUERY, { namespace: NAMESPACE }, "Agents");
    const entries = (data.pluginKVList && data.pluginKVList.entries) || [];
    agents = entries
      .map((entry) => {
        try {
          const parsed = JSON.parse(entry.value);
          parsed.model = entry.key;
          return parsed;
        } catch (err) {
          return null;
        }
      })
      .filter((agent) => agent && agent.chatModel && agent.imageModel);
    render();
    setStatus("");
  } catch (err) {
    setStatus(err.message || "加载失败", "error");
  }
}

function render() {
  el.rows.textContent = "";
  el.empty.hidden = agents.length > 0;
  el.table.hidden = agents.length === 0;

  for (const agent of agents) {
    const row = document.createElement("tr");
    row.appendChild(cell(agent.model));
    row.appendChild(cell(agent.chatModel));
    row.appendChild(cell(agent.imageModel));
    row.appendChild(cell(agent.imageSize || BUILTIN_IMAGE_SIZE));
    row.appendChild(cell(storageLabel(agent.storageId)));

    const actions = document.createElement("td");
    actions.className = "row-actions";

    const edit = document.createElement("button");
    edit.type = "button";
    edit.className = "link";
    edit.textContent = "编辑";
    edit.addEventListener("click", () => startEdit(agent));

    const remove = document.createElement("button");
    remove.type = "button";
    remove.className = "link danger";
    remove.textContent = "删除";
    remove.addEventListener("click", () => removeAgent(agent.model));

    actions.appendChild(edit);
    actions.appendChild(remove);
    row.appendChild(actions);
    el.rows.appendChild(row);
  }
}

function cell(value) {
  const td = document.createElement("td");
  td.textContent = value;
  return td;
}

function storageIdField() {
  const id = Number(el.storageId.value);
  if (!isFinite(id) || id < 1) {
    return 0;
  }
  return Math.floor(id);
}

function storageLabel(id) {
  const value = Number(id);
  if (!isFinite(value) || value < 1) {
    return "系统默认";
  }
  const hit = storages.find((item) => item.id === value);
  if (!hit) {
    return "id=" + value;
  }
  return hit.name + " · " + hit.type + " · id=" + value;
}

// loadStorages fills the storage picker. Only active file-based storages can hold
// image bytes, so database and archived storages are left out.
async function loadStorages() {
  try {
    const data = await graphql(STORAGE_QUERY, {}, "Storages");
    const edges = (data.dataStorages && data.dataStorages.edges) || [];
    storages = edges
      .map((edge) => edge.node)
      .filter((node) => node && node.type !== "database" && node.status !== "archived");
    renderStorageOptions();
    el.storageHint.textContent = storages.length
      ? "必须选文件型存储（S3 / fs / GCS / WebDAV），数据库存储放不了图片。"
      : "没有可用的文件型存储：请先在「数据存储」里加一个 S3 等文件型存储并启用。";
  } catch (err) {
    storages = [];
    renderStorageOptions();
    el.storageHint.textContent = "无法读取存储列表（需要 read_data_storages 授权）。";
  }
}

function renderStorageOptions(selected) {
  const current = selected === undefined ? el.storageId.value : String(selected || "");
  el.storageId.textContent = "";

  const fallback = document.createElement("option");
  fallback.value = "";
  fallback.textContent = "系统默认存储";
  el.storageId.appendChild(fallback);

  for (const storage of storages) {
    const option = document.createElement("option");
    option.value = String(storage.id);
    option.textContent = storage.name + " · " + storage.type + " · id=" + storage.id;
    el.storageId.appendChild(option);
  }

  // Keep an id that is not in the list (for example a storage the page cannot read).
  if (current && !storages.some((storage) => String(storage.id) === current)) {
    const extra = document.createElement("option");
    extra.value = current;
    extra.textContent = "id=" + current;
    el.storageId.appendChild(extra);
  }
  el.storageId.value = current;
}

function startEdit(agent) {
  editing = agent.model;
  el.formTitle.textContent = "编辑 agent：" + agent.model;
  el.model.value = agent.model;
  el.model.disabled = true;
  el.chatModel.value = agent.chatModel || "";
  el.imageModel.value = agent.imageModel || "";
  el.imageSize.value = agent.imageSize || "";
  el.systemPrompt.value = agent.systemPrompt || "";
  renderStorageOptions(agent.storageId || "");
  el.save.textContent = "更新";
  el.cancel.hidden = false;
  setStatus("");
}

function resetForm() {
  editing = "";
  el.formTitle.textContent = "新增 agent";
  el.form.reset();
  renderStorageOptions("");
  el.model.disabled = false;
  el.save.textContent = "保存";
  el.cancel.hidden = true;
}

async function save(event) {
  event.preventDefault();
  const model = el.model.value.trim();
  const chatModel = el.chatModel.value.trim();
  const imageModel = el.imageModel.value.trim();
  if (!model || !chatModel || !imageModel) {
    setStatus("自定义模型名、对话模型、生图模型都必填", "error");
    return;
  }
  const value = JSON.stringify({
    chatModel: chatModel,
    imageModel: imageModel,
    imageSize: el.imageSize.value.trim(),
    storageId: storageIdField(),
    systemPrompt: el.systemPrompt.value.trim(),
  });
  el.save.disabled = true;
  setStatus("保存中…");
  try {
    await graphql(SET_MUTATION, { namespace: NAMESPACE, key: model, value: value }, "SetAgent");
    resetForm();
    await load();
    setStatus("已保存", "ok");
  } catch (err) {
    setStatus(err.message || "保存失败", "error");
  } finally {
    el.save.disabled = false;
  }
}

async function removeAgent(model) {
  if (!window.confirm("删除 agent " + model + "？")) {
    return;
  }
  setStatus("删除中…");
  try {
    await graphql(DELETE_MUTATION, { namespace: NAMESPACE, key: model }, "DeleteAgent");
    if (editing === model) {
      resetForm();
    }
    await load();
    setStatus("已删除", "ok");
  } catch (err) {
    setStatus(err.message || "删除失败", "error");
  }
}

el.form.addEventListener("submit", save);
el.cancel.addEventListener("click", () => {
  resetForm();
  setStatus("");
});
el.reload.addEventListener("click", async () => {
  await loadStorages();
  await load();
});

window.axonhub.ready().then(async () => {
  // Storages must be loaded first: the table resolves storage ids to names.
  await loadStorages();
  await load();
});
