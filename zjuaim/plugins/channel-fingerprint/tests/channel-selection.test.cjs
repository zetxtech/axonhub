const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");

const source = path.join(__dirname, "..", "plugin", "ui", "fingerprint");
const id = (n) => `gid://axonhub/Channel/${n}`;
const list = Array.from({ length: 146 }, (_, i) => ({ id: id(i + 1), name: `Channel ${i + 1}`, type: "openai", status: "enabled" }));
const argon = "[0.06][官逆]gemini-4-argon";
const neon = "[0.03][官逆]gemini-4-neon-high";
const oldNeon = "[0.03][官逆]gemini-4-neon";
const selected = {
  ...list[145], defaultTestModel: argon, supportedModels: [argon, neon],
  allModelEntries: [
    { requestModel: argon, actualModel: argon, source: "direct" },
    { requestModel: "gemini-4-neon-c", actualModel: neon, source: "mapping" },
  ],
  credentials: { apiKeys: ["synthetic-key"] },
};
const other = {
  ...list[0], defaultTestModel: "other-model", supportedModels: ["other-model"],
  allModelEntries: [{ requestModel: "other-model", actualModel: "other-model", source: "direct" }],
  credentials: { apiKeys: [] },
};
const calls = [];
const nodes = new Map();
const getNode = (selector) => {
  if (!nodes.has(selector)) {
    const classes = new Set();
    nodes.set(selector, {
      value: "", textContent: "", disabled: false, checked: false,
      classList: { add: (v) => classes.add(v), remove: (v) => classes.delete(v), toggle: (v, on) => on ? classes.add(v) : classes.delete(v), contains: (v) => classes.has(v) },
      addEventListener() {},
    });
  }
  return nodes.get(selector);
};
let releaseSlow, slowRequested;
let delayDetail = false;
let firstPageRequested, secondPageRequested, releaseFirstPage, releaseSecondPage;
const firstPage = new Promise(resolve => { firstPageRequested = resolve; });
const secondPage = new Promise(resolve => { secondPageRequested = resolve; });
const ctx = vm.createContext({
  window: { axonhub: {
    ready: async () => ({ context: { channel: selected.id, model: selected.defaultTestModel }, config: {} }),
    graphql: async (query, vars) => {
      calls.push({ query, vars });
      if (query.includes("FingerprintChannels(")) {
        assert.doesNotMatch(query, /credentials/);
        const first = !vars.after;
        await new Promise(resolve => {
          if (first) {
            releaseFirstPage = resolve;
            firstPageRequested();
          } else {
            releaseSecondPage = resolve;
            secondPageRequested();
          }
        });
        const rows = first ? list.slice(0, 100) : list.slice(100);
        return { data: { channels: { edges: rows.map(node => ({ node })), pageInfo: { hasNextPage: first, endCursor: first ? "cursor100" : "cursor146" } } } };
      }
      if (query.includes("FingerprintChannel(")) {
        if (delayDetail && vars.id === selected.id) {
          slowRequested();
          await new Promise(resolve => { releaseSlow = resolve; });
        }
        const node = vars.id === selected.id ? selected : vars.id === other.id ? other : null;
        return { data: { channels: { edges: node ? [{ node }] : [] } } };
      }
      throw Error("Unexpected query");
    },
  } },
  document: { querySelector: getNode },
  performance, console,
});
vm.runInContext(fs.readFileSync(path.join(source, "dataset.js"), "utf8").replace("export default ", "const DATASET = "), ctx);
vm.runInContext(fs.readFileSync(path.join(source, "app.js"), "utf8").replace('import DATASET from "./dataset.js";', "").replace(/\nboot\(\);\s*$/, "\n"), ctx);
const check = code => vm.runInContext(code, ctx);
const clone = value => JSON.parse(JSON.stringify(value));
check(`
  createCombobox = ({ root, onChange, allowCustom }) => {
    let options = [], value = "";
    return {
      setOptions(next) { options = next; if (!allowCustom && !next.some(o => o.value === value)) value = ""; },
      getOptions() { return options; },
      getValue() { return value; },
      setValue(next, { silent = false } = {}) {
        value = options.some(o => o.value === next) || allowCustom ? next : "";
        if (!silent) onChange?.({ value });
      },
      setDisabled(disabled) { this.disabled = disabled; },
    };
  };
  loadHistory = async () => {};
`);
const setChannel = channelID => check(`combos["channel-combo"].setValue(${JSON.stringify(channelID)}, { silent: true })`);
const setModel = model => check(`combos["model-combo"].setValue(${JSON.stringify(model)})`);
const currentModel = () => check('combos["model-combo"].getValue()');
(async () => {
  const boot = check("boot()");
  await firstPage;
  assert.ok(calls[0].query.includes("FingerprintChannel("));
  assert.equal(check("state.channels.length"), 1);
  assert.equal(check('combos["channel-combo"].getValue()'), selected.id);
  assert.equal(currentModel(), argon);
  assert.equal(getNode("#run-button").disabled, false);
  assert.equal(check("state.channels[0].credentials"), undefined);
  releaseFirstPage();
  await secondPage;
  assert.equal(check("state.channels.length"), 101);
  assert.equal(check('combos["channel-combo"].getValue()'), selected.id);
  assert.equal(currentModel(), argon);
  releaseSecondPage();
  await boot;
  assert.equal(check("state.channels.length"), 146);
  assert.equal(check('combos["channel-combo"].getValue()'), selected.id);
  assert.equal(currentModel(), argon);
  assert.deepEqual(calls.filter(x => x.query.includes("FingerprintChannels(")).map(x => x.vars.after), [null, "cursor100"]);
  assert.deepEqual(calls.filter(x => x.query.includes("FingerprintChannel(")).map(x => x.vars.id), [selected.id]);
  assert.deepEqual(clone(check('combos["model-combo"].getOptions().map(o => o.value)')), [argon, "gemini-4-neon-c", neon]);
  setModel("gemini-4-neon-c");
  assert.equal(check('resolveActualModel(combos["model-combo"].getValue())'), neon);
  setModel(neon);
  assert.equal(check('resolveActualModel(combos["model-combo"].getValue())'), neon);
  setModel(oldNeon);
  assert.equal(currentModel(), "");
  await check("run()");
  assert.match(getNode("#run-status").textContent, /请选择|请先选择/);
  ctx.oldNeon = oldNeon;
  await check("onChannelChange(oldNeon)");
  assert.equal(currentModel(), "");
  assert.match(getNode("#run-status").textContent, /不在当前渠道配置中/);
  // A pending detail response for a former selection may not overwrite a newer channel.
  delayDetail = true;
  const started = new Promise(resolve => { slowRequested = resolve; });
  const pending = check("onChannelChange()");
  await started;
  setChannel(other.id);
  await check("onChannelChange()");
  releaseSlow();
  await pending;
  assert.equal(check("currentChannel().id"), other.id);
  assert.equal(currentModel(), "other-model");
  assert.equal(getNode("#key-manual").classList.contains("hidden"), false);
  console.log("Passed immediate deep-link preselection while both list pages are blocked, progressive pagination, valid alias/direct IDs, obsolete model rejection and stale selection race.");
})().catch(error => { console.error(error); process.exitCode = 1; });
