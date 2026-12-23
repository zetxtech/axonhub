#!/usr/bin/env bash
# Print a short-lived admin JWT for the AxonHub admin GraphQL API, signed with
# the instance's system_jwt_secret_key read from the Postgres container.
#
# Usage: ./make-admin-token.sh [db-container] [db-name] [db-user]
#   defaults: postgresql-axonhub axonhub axonhub
#
# The token is valid for 2 hours and identifies user_id=1 (the bootstrap admin).
# Treat it like a password: print to terminal only, never write to disk.
set -euo pipefail

DB_CONTAINER="${1:-postgresql-axonhub}"
DB_NAME="${2:-axonhub}"
DB_USER="${3:-axonhub}"

SECRET="$(docker exec "$DB_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -t -A -c \
  "select value from systems where key='system_jwt_secret_key'")"
SECRET="$SECRET" python3 - <<'PY'
import base64, hashlib, hmac, json, os, time

secret = os.environ["SECRET"].strip()
now = int(time.time())

def b64(obj):
    return base64.urlsafe_b64encode(json.dumps(obj).encode()).rstrip(b"=").decode()

header = b64({"alg": "HS256", "typ": "JWT"})
payload = b64({"user_id": 1, "iat": now, "auth_time": now, "exp": now + 7200})
sig = base64.urlsafe_b64encode(
    hmac.new(secret.encode(), f"{header}.{payload}".encode(), hashlib.sha256).digest()
).rstrip(b"=").decode()
print(f"{header}.{payload}.{sig}")
PY
