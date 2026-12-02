#!/usr/bin/env bash
# Build image and push to GHCR (GitHub Container Registry).
# Modes stay local (gitignored) and are mounted at runtime via compose.
#
# Usage:
#   export GITHUB_TOKEN=ghp_...   # package:write scope
#   export GITHUB_USER=Sasha212015
#   ./build.sh
#   ./build.sh v1.2.3             # optional tag
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

USER_LC="$(echo "${GITHUB_USER:-Sasha212015}" | tr '[:upper:]' '[:lower:]')"
IMAGE="${IMAGE:-ghcr.io/${USER_LC}/zoombots-go}"
VERSION_TAG="${1:-}"
if [[ -z "$VERSION_TAG" ]]; then
  VERSION_TAG="$(git rev-parse --short HEAD 2>/dev/null || echo latest)"
fi

echo "==> Building $IMAGE:$VERSION_TAG"
docker build -t "$IMAGE:$VERSION_TAG" -t "$IMAGE:latest" .

if [[ -z "${GITHUB_TOKEN:-}" ]]; then
  echo "GITHUB_TOKEN not set — skip push. Image built locally:"
  echo "  $IMAGE:$VERSION_TAG"
  echo "  $IMAGE:latest"
  exit 0
fi

echo "==> Login ghcr.io as ${GITHUB_USER:-$USER_LC}"
echo "$GITHUB_TOKEN" | docker login ghcr.io -u "${GITHUB_USER:-$USER_LC}" --password-stdin

echo "==> Push $IMAGE:$VERSION_TAG and :latest"
docker push "$IMAGE:$VERSION_TAG"
docker push "$IMAGE:latest"
echo "Done: $IMAGE:$VERSION_TAG"
