#!/usr/bin/env bash
# Build the ZJUAIM AxonHub image from this source tree.
#
# Usage:
#   zjuaim/build/build-image.sh [--tag TAG] [--ref REF] [--work-dir DIR] [--no-verify]
#
# Environment overrides:
#   GOPROXY        Go module proxy          (default https://goproxy.cn,direct)
#   NPM_REGISTRY   npm registry for pnpm   (default https://registry.npmmirror.com)
#   VERSION        binary version string    (default git describe)
#
# Requirements: docker, git, tar. Everything builds inside containers; caches
# live under <work-dir>/.cache so reruns are fast.
set -euo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$REPO"

TAG="axonhub:local"
REF="HEAD"
SKIP_VERIFY=0
WORK_DIR="zjuaim/build/.build"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --tag) TAG="$2"; shift 2 ;;
    --ref) REF="$2"; shift 2 ;;
    --work-dir) WORK_DIR="$2"; shift 2 ;;
    --no-verify) SKIP_VERIFY=1; shift ;;
    -h|--help) sed -n '2,14p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 1 ;;
  esac
done

GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
NPM_REGISTRY="${NPM_REGISTRY:-https://registry.npmmirror.com}"
VERSION="${VERSION:-$(cat "$REPO/internal/build/VERSION")}"
COMMIT="$(git -C "$REPO" rev-parse --short HEAD 2>/dev/null || echo unknown)"
if [[ "$WORK_DIR" != /* ]]; then WORK_DIR="$REPO/$WORK_DIR"; fi
SRC="$WORK_DIR/src"
DOCKERFILE="$REPO/zjuaim/build/Dockerfile"

log() { printf '\n== %s\n' "$*"; }

mkdir -p "$WORK_DIR/.cache/gomod" "$WORK_DIR/.cache/gobuild" "$WORK_DIR/.cache/pnpm"

log "1/5 exporting source at ${REF} (${VERSION})"
# Build containers run as root, so a previous run can leave root-owned files
# under $SRC that a plain rm cannot remove. Clear the tree as root instead.
docker run --rm -v "$WORK_DIR":/work alpine sh -c "rm -rf /work/src"
mkdir -p "$SRC"
git -C "$REPO" archive "$REF" | tar -x -C "$SRC"

log "2/5 building the frontend (node:22-alpine + pnpm)"
docker run --rm \
  -v "$SRC":/build \
  -v "$WORK_DIR/.cache/pnpm":/pnpm-store \
  -w /build/frontend \
  -e COREPACK_NPM_REGISTRY="$NPM_REGISTRY" \
  node:22-alpine sh -c "
    set -e
    corepack enable
    pnpm install --frozen-lockfile --store-dir /pnpm-store --registry=$NPM_REGISTRY
    pnpm build
  "

log "3/5 embedding the frontend assets (go:embed source of truth)"
find "$SRC/internal/server/static/dist" -mindepth 1 ! -name '.gitkeep' -delete 2>/dev/null || true
mkdir -p "$SRC/internal/server/static/dist"
cp -r "$SRC/frontend/dist/." "$SRC/internal/server/static/dist/"

log "4/5 building the backend (golang:1.27.5-alpine3.24)"
docker run --rm \
  -v "$SRC":/build \
  -v "$WORK_DIR/.cache/gomod":/go/pkg/mod \
  -v "$WORK_DIR/.cache/gobuild":/root/.cache/go-build \
  -w /build \
  -e GOPROXY="$GOPROXY" -e CGO_ENABLED=0 -e VERSION="$VERSION" -e COMMIT="$COMMIT" -e SKIP_VERIFY="$SKIP_VERIFY" \
  golang:1.27.5-alpine3.24 sh -c '
    set -e
    go build -tags=nomsgpack -ldflags "-s -w \
      -X github.com/looplj/axonhub/internal/build.Version=$VERSION \
      -X github.com/looplj/axonhub/internal/build.Commit=$COMMIT \
      -X github.com/looplj/axonhub/internal/build.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
      -o axonhub ./cmd/axonhub
    case "$VERSION" in
      *[0-9].[0-9].[0-9]*) ;;
      *) echo "build version is not a semver: $VERSION" >&2; exit 1 ;;
    esac
    if [ "$SKIP_VERIFY" != "1" ]; then
      ./scripts/verify-go-sse-dependency-test.sh
      ./scripts/verify-go-sse-dependency.sh ./axonhub
    fi
  '

log "5/5 assembling the runtime image"
cp "$SRC/axonhub" "$WORK_DIR/axonhub"
cp "$DOCKERFILE" "$WORK_DIR/Dockerfile"
docker build -t "$TAG" "$WORK_DIR"

echo
echo "done. image: $TAG"
echo "next: point your compose service at this tag and run 'docker compose up -d'"
