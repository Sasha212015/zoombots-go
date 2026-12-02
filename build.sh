#!/usr/bin/env bash
# Build image (modes + secret.key + names.txt baked in) and push to GHCR.
#
# Token and optional user from .env (gitignored):
#   GITHUB_TOKEN=ghp_...
#   GITHUB_USER=Sasha212015
#
#   ./build.sh [tag]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

if [[ -f .env ]]; then
  set -a
  # shellcheck disable=SC1091
  source .env
  set +a
fi

GITHUB_USER="${GITHUB_USER:-Sasha212015}"
GITHUB_TOKEN="${GITHUB_TOKEN:-}"

USER_LC="$(echo "$GITHUB_USER" | tr '[:upper:]' '[:lower:]')"
IMAGE="${IMAGE:-ghcr.io/${USER_LC}/zoombots-go}"
VERSION_TAG="${1:-}"
if [[ -z "$VERSION_TAG" ]]; then
  VERSION_TAG="$(git rev-parse --short HEAD 2>/dev/null || echo latest)"
fi

if [[ ! -d modes ]] || [[ -z "$(ls -A modes 2>/dev/null)" ]]; then
  echo "error: ./modes is empty — needed to bake into image"
  exit 1
fi
if [[ ! -f secret.key ]]; then
  echo "error: ./secret.key missing — needed to bake into image"
  exit 1
fi
if [[ ! -f names.txt ]]; then
  echo "warn: ./names.txt missing — creating empty file for image bake"
  : > names.txt
fi

echo "==> Building $IMAGE:$VERSION_TAG (modes + secret.key + names.txt)"
docker build -t "$IMAGE:$VERSION_TAG" -t "$IMAGE:latest" .

if [[ -z "$GITHUB_TOKEN" ]]; then
  echo "GITHUB_TOKEN empty (.env or env) — built locally only:"
  echo "  $IMAGE:$VERSION_TAG"
  exit 0
fi

echo "==> Login ghcr.io as $GITHUB_USER"
echo "$GITHUB_TOKEN" | docker login ghcr.io -u "$GITHUB_USER" --password-stdin

echo "==> Push"
docker push "$IMAGE:$VERSION_TAG"
docker push "$IMAGE:latest"
echo "Done: $IMAGE:$VERSION_TAG"
