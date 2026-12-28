#!/usr/bin/env bash
# 拉取 GHCR 统一预构建镜像（ghcr.io/gmliy/aclex），拉不到时自动回退本地构建。
# 用法：
#   pull-or-build.sh ensure   本地已有镜像则跳过，否则 pull，失败 build
#   pull-or-build.sh refresh  强制 pull 最新，失败 build（更新时用）
# 环境变量 ACLEX_BUILD_LOCAL=1 时跳过 pull，直接本地构建。
set -uo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

_ENV_TAG_OVERRIDE="${ACLEX_TAG-}"
_ENV_BUILD_LOCAL_OVERRIDE="${ACLEX_BUILD_LOCAL-}"
if [[ -f "${ROOT_DIR}/.env" && -f "${ROOT_DIR}/scripts/lib-env.sh" ]]; then
  # shellcheck disable=SC1091
  source "${ROOT_DIR}/scripts/lib-env.sh"
  load_env_file "${ROOT_DIR}/.env"
fi
if [[ -n "$_ENV_TAG_OVERRIDE" ]]; then
  ACLEX_TAG="$_ENV_TAG_OVERRIDE"
fi
if [[ -n "$_ENV_BUILD_LOCAL_OVERRIDE" ]]; then
  ACLEX_BUILD_LOCAL="$_ENV_BUILD_LOCAL_OVERRIDE"
fi

MODE="${1:-ensure}"
TAG="${ACLEX_TAG:-latest}"
IMAGE="ghcr.io/gmliy/aclex:${TAG}"

build_local() {
  echo "[Aclex] 本地构建统一镜像（${IMAGE}）..."
  # shellcheck disable=SC2086
  docker compose build ${ACLEX_BUILD_ARGS:-} api
}

if [[ "${ACLEX_BUILD_LOCAL:-}" == "1" ]]; then
  build_local
  exit $?
fi

if [[ "$MODE" == "ensure" ]]; then
  if docker image inspect "${IMAGE}" >/dev/null 2>&1; then
    echo "[Aclex] 预构建镜像已存在，跳过拉取。"
    exit 0
  fi
fi

echo "[Aclex] 正在拉取统一预构建镜像（${IMAGE}）..."
if docker compose pull api; then
  docker compose pull postgres redis >/dev/null 2>&1 || true
  echo "[Aclex] 预构建镜像拉取完成。"
  exit 0
fi

echo "[Aclex] 预构建镜像拉取失败，回退本地构建（首次发布前或网络受限时属正常）。"
build_local
