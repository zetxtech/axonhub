#!/usr/bin/env bash
# Install (or upgrade) a ZJUAIM plugin against an AxonHub instance and grant the
# permissions it needs.
#
# Usage:
#   BASE_URL=https://your-host TOKEN=<admin JWT> ./install-plugin.sh [plugin.axplugin]
#
# Defaults target the channel-fingerprint plugin. Override for another plugin:
#   PLUGIN_ID=zjuaim.image-agent \
#   GRANTED_PERMISSIONS='images,read_data_storages' \
#   GRANTED_NETWORK='' \
#   BASE_URL=... TOKEN=... ./install-plugin.sh ../plugins/image-agent/dist/zjuaim.image-agent-0.1.0.axplugin
#
# The admin JWT can be minted with ./make-admin-token.sh. Installing a package
# with an existing plugin id upgrades it in place (permissions are kept, then
# re-applied by the enable call below).
set -euo pipefail

BASE_URL="${BASE_URL:?set BASE_URL, e.g. https://your-host}"
TOKEN="${TOKEN:?set TOKEN (admin JWT, see make-admin-token.sh)}"
PLUGIN_FILE="${1:-../plugins/channel-fingerprint/dist/zjuaim.channel-fingerprint-0.3.2.axplugin}"
PLUGIN_ID="${PLUGIN_ID:-zjuaim.channel-fingerprint}"
# Comma-separated granted permissions and network rules.
GRANTED_PERMISSIONS="${GRANTED_PERMISSIONS:-read_channels,write_channels}"
GRANTED_NETWORK="${GRANTED_NETWORK-^https://.+\$}"

if [[ ! -f "$PLUGIN_FILE" ]]; then
  echo "plugin file not found: $PLUGIN_FILE" >&2
  exit 1
fi

echo "== uploading $PLUGIN_FILE"
# Submit the full authorization set with the package: on an upgrade that widens
# permissions, events, hooks or UI entries the first call only returns a preview,
# so the grants must be part of the same request.
OPERATIONS="$(GRANTED_PERMISSIONS="$GRANTED_PERMISSIONS" GRANTED_NETWORK="$GRANTED_NETWORK" python3 -c '
import json, os
perms = [p.strip() for p in os.environ.get("GRANTED_PERMISSIONS", "").split(",") if p.strip()]
network = [n.strip() for n in os.environ.get("GRANTED_NETWORK", "").split(",") if n.strip()]
print(json.dumps({
    "query": "mutation Install($file: Upload!, $perms: [String!], $network: [String!]) { "
             "installPlugin(file: $file, grantedPermissions: $perms, grantedNetwork: $network) { "
             "plugin { id pluginID version enabled runtimeStatus } } }",
    "variables": {"file": None, "perms": perms, "network": network},
}))
')"
curl -sS -X POST "$BASE_URL/admin/graphql" \
  -H "Authorization: Bearer $TOKEN" \
  -F "operations=$OPERATIONS" \
  -F 'map={"0":["variables.file"]}' \
  -F "0=@${PLUGIN_FILE};type=application/zip"
echo

echo "== resolving plugin id ($PLUGIN_ID)"
PLUGIN_GID="$(curl -sS -X POST "$BASE_URL/admin/graphql" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"query":"query { plugins { id pluginID } }"}' | PLUGIN_ID="$PLUGIN_ID" python3 -c '
import json, os, sys
plugin_id = os.environ["PLUGIN_ID"]
items = json.load(sys.stdin)["data"]["plugins"]
hit = next((p for p in items if p["pluginID"] == plugin_id), None)
if not hit:
    sys.exit("plugin %s not found after install" % plugin_id)
print(hit["id"])
')"
echo "plugin gid: $PLUGIN_GID"

echo "== granting permissions and enabling"
PLUGIN_GID="$PLUGIN_GID" GRANTED_PERMISSIONS="$GRANTED_PERMISSIONS" GRANTED_NETWORK="$GRANTED_NETWORK" \
python3 - "$BASE_URL" "$TOKEN" <<'PY'
import json, os, subprocess, sys

base, token = sys.argv[1:3]
gid = os.environ["PLUGIN_GID"]

def split(value):
    return [item.strip() for item in value.split(",") if item.strip()]

perms = split(os.environ.get("GRANTED_PERMISSIONS", ""))
network = split(os.environ.get("GRANTED_NETWORK", ""))

query = (
    "mutation($id: ID!, $perms: [String!]!, $network: [String!]!) { enablePlugin(id: $id, "
    "grantedPermissions: $perms, grantedNetwork: $network) "
    "{ pluginID version enabled runtimeStatus grantedPermissions grantedNetwork } }"
)
body = json.dumps({"query": query, "variables": {"id": gid, "perms": perms, "network": network}})
out = subprocess.run(
    ["curl", "-sS", "-X", "POST", f"{base}/admin/graphql",
     "-H", f"Authorization: Bearer {token}",
     "-H", "Content-Type: application/json",
     "-d", body],
    capture_output=True, text=True, check=True,
)
print(out.stdout)
PY

echo
echo "note: channel-fingerprint users on a non-default host must update the plugin"
echo "      config (dubiasURL / veridropURL) to https://<your-host>/fp-dubias and /fp-veridrop"
