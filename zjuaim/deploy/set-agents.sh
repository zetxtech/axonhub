#!/usr/bin/env bash
# Create or update the image-agent bindings in the zjuaim.image-agent plugin:
# one agent per image model, so a client can call `agent.<image-model>` as a
# chat model and get an image back as a markdown link.
#
# Usage:
#   BASE_URL=https://your-host TOKEN=<admin JWT> ./set-agents.sh
#
# Override the defaults with env vars:
#   CHAT_MODEL=gpt-6.2-sol   conversation model every agent rewrites to
#   STORAGE_ID=2             DataStorage id for generated images (file-type only)
#   IMAGE_SIZE=              fallback size; empty means the built-in 1024x1024
#   MODELS="a b c"           image models to bind (default: the list below)
#   VIRTUAL_CHANNEL_NAME=... channel that publishes the agent models (created on
#                            first run); the console's model pickers list enabled
#                            channel models, not plugin KV entries
#
# The admin JWT can be minted with ./make-admin-token.sh. The plugin must be
# installed and enabled first (see install-plugin.sh); its plugin GraphQL
# endpoint is /admin/plugins/zjuaim.image-agent/graphql.
#
# Keys live in the plugin KV namespace "agents"; the key grammar is
# ^[A-Za-z0-9_.:-]{1,128}$, so model names containing brackets cannot be used
# as keys (bind those under a normalised name and put the real model in
# imageModel).
set -euo pipefail

BASE_URL="${BASE_URL:?set BASE_URL, e.g. https://your-host}"
TOKEN="${TOKEN:?set TOKEN (admin JWT, see make-admin-token.sh)}"
CHAT_MODEL="${CHAT_MODEL:-gpt-6.2-sol}"
STORAGE_ID="${STORAGE_ID:-2}"
IMAGE_SIZE="${IMAGE_SIZE-}"
MODELS="${MODELS:-gpt-image-2 gpt-image-2.5 gpt-image-2.5-flare gpt-image-2.5-sunburst \
gpt-image-2.6 gpt-image-2.6-flare gpt-image-2.6-sunburst \
nano-banana-2.1 nano-banana-3 gemini-3-pro-image gemini-3-pro-image-preview}"

CHAT_MODEL="$CHAT_MODEL" STORAGE_ID="$STORAGE_ID" IMAGE_SIZE="$IMAGE_SIZE" MODELS="$MODELS" \
BASE_URL="$BASE_URL" TOKEN="$TOKEN" CHANNEL_ID="${CHANNEL_ID:-}" python3 - <<'PY'
import json, os, subprocess, sys

base = os.environ["BASE_URL"]
token = os.environ["TOKEN"]
endpoint = f"{base}/admin/plugins/zjuaim.image-agent/graphql"
storage_id = int(os.environ.get("STORAGE_ID") or 0)

mutation = ('mutation Set($key: String!, $value: String!) { '
            'setPluginKV(namespace: "agents", key: $key, value: $value) { key } }')

failed = 0
keys = []
for model in os.environ["MODELS"].split():
    key = "agent." + model
    keys.append(key)
    value = json.dumps({
        "chatModel": os.environ["CHAT_MODEL"],
        "imageModel": model,
        "imageSize": os.environ.get("IMAGE_SIZE", ""),
        "storageId": storage_id,
        "systemPrompt": "",
    })
    body = json.dumps({"query": mutation, "variables": {"key": key, "value": value}})
    res = subprocess.run(["curl", "-sS", "-X", "POST", endpoint,
                          "-H", f"Authorization: Bearer {token}",
                          "-H", "Content-Type: application/json", "-d", body],
                         capture_output=True, text=True)
    ok = '"errors"' not in res.stdout
    failed += 0 if ok else 1
    print(("OK   " if ok else "FAIL ") + key + ("" if ok else "  " + res.stdout.strip()[:200]))

# Model suggestions in the console (API key "allowed models") come from the
# supported models of enabled channels, so a plugin-provided model only becomes
# selectable after it is declared on a channel. A dedicated virtual channel is
# kept for that: it publishes the names and never receives traffic, because the
# request hook rewrites agent.* to the conversation model before routing.
channel_name = os.environ.get("VIRTUAL_CHANNEL_NAME") or "ZJUAIM 生图 Agent（虚拟渠道）"


def admin(query, variables=None):
    payload = json.dumps({"query": query, "variables": variables or {}})
    res = subprocess.run(["curl", "-sS", "-X", "POST", f"{base}/admin/graphql",
                          "-H", f"Authorization: Bearer {token}",
                          "-H", "Content-Type: application/json", "-d", payload],
                         capture_output=True, text=True)
    return json.loads(res.stdout)


listing = admin('query { channels(first: 500) { edges { node { id name supportedModels manualModels } } } }')
edges = ((listing.get("data") or {}).get("channels") or {}).get("edges") or []
current = next((e["node"] for e in edges if e["node"]["name"] == channel_name), None)

if current is None:
    created = admin(
        'mutation C($input: CreateChannelInput!) { createChannel(input: $input) { id name status } }',
        {"input": {
            "type": "openai",
            "baseURL": "http://127.0.0.1:9/v1",
            "name": channel_name,
            "credentials": {"apiKey": "virtual-no-upstream"},
            "supportedModels": keys,
            "manualModels": keys,
            "defaultTestModel": keys[0],
            "autoSyncSupportedModels": False,
            "remark": "仅用于把 agent.* 虚拟模型暴露到控制台的模型下拉框；"
                      "这些请求由 zjuaim.image-agent 插件在请求钩子里改写，不会发到这个地址。",
        }})
    node = (created.get("data") or {}).get("createChannel")
    if not node:
        failed += 1
        print("FAIL creating virtual channel " + channel_name + "  " + json.dumps(created)[:200])
    else:
        admin('mutation U($id: ID!, $status: ChannelStatus!) { '
              'updateChannelStatus(id: $id, status: $status) { id status } }',
              {"id": node["id"], "status": "enabled"})
        print("OK   created virtual channel " + channel_name + " with " + str(len(keys)) + " models")
else:
    supported = list(dict.fromkeys((current.get("supportedModels") or []) + keys))
    manual = list(dict.fromkeys((current.get("manualModels") or []) + keys))
    # appendSupportedModels is not implemented in the biz layer, so the full
    # list has to be sent or the other models would be dropped.
    updated = admin('mutation U($id: ID!, $input: UpdateChannelInput!) { '
                    'updateChannel(id: $id, input: $input) { id name supportedModels } }',
                    {"id": current["id"], "input": {"supportedModels": supported, "manualModels": manual}})
    ok = "updateChannel" in json.dumps(updated.get("data") or {})
    failed += 0 if ok else 1
    print(("OK   " if ok else "FAIL ") + "virtual channel " + channel_name +
          " declares " + str(len(supported)) + " models" + ("" if ok else "  " + json.dumps(updated)[:200]))

listing = admin('query { channels(first: 500) { edges { node { name status supportedModels } } } }')
enabled = set()
for edge in ((listing.get("data") or {}).get("channels") or {}).get("edges") or []:
    if edge["node"]["status"] == "enabled":
        enabled.update(edge["node"]["supportedModels"] or [])
missing = [k for k in keys if k not in enabled]
if missing:
    failed += 1
    print("FAIL not offered by any enabled channel: " + " ".join(missing))
else:
    print("OK   all " + str(len(keys)) + " agent models are offered by an enabled channel")

sys.exit(1 if failed else 0)
PY

echo "== done; agents stored in plugin KV namespace 'agents'"
