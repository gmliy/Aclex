#!/usr/bin/env bash
# 拉取 GHCR 预构建镜像，拉不到（首次发布前、网络问题、不支持的架构等）
# 自动回退本地构建。用法：
#   pull-or-build.sh ensure   本地已有镜像则跳过，否则 pull，失败 build
#   pull-or-build.sh refresh  强制 pull 最新，失败 build（更新时用）
# 环境变量 ACLEX_BUILD_LOCAL=1 时跳过 pull，直接本地构建
# （改过源码、或需要自定义 NEXT_PUBLIC_API_URL 时用）。
set -uo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

# Respect explicit environment overrides first, then read .env safely as data
# so ACLEX_TAG and ACLEX_BUILD_LOCAL set in .env actually take effect.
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
SERVICES=(api parser recorder web)
TAG="${ACLEX_TAG:-latest}"

build_local() {
  echo "[Aclex] 本地构建镜像（${SERVICES[*]}）..."
  # shellcheck disable=SC2086
  docker compose build ${ACLEX_BUILD_ARGS:-} "${SERVICES[@]}"
}

if [[ "${ACLEX_BUILD_LOCAL:-}" == "1" ]]; then
  build_local
  exit $?
fi

if [[ "$MODE" == "ensure" ]]; then
  missing=0
  for svc in "${SERVICES[@]}"; do
    if ! docker image inspect "ghcr.io/gmliy/aclex-${svc}:${TAG}" >/dev/null 2>&1; then
      missing=1
      break
    fi
  done
  if [[ "$missing" == "0" ]]; then
    echo "[Aclex] 预构建镜像已存在，跳过拉取。"
    exit 0
  fi
fi

# docker-socket-proxy 是第三方镜像（Docker Hub），单独拉，失败不阻断（compose up 时会再试）。
docker compose pull docker-socket-proxy || echo "[Aclex] docker-socket-proxy 拉取失败，启动时将重试。"

echo "[Aclex] 正在拉取预构建镜像（ghcr.io/gmliy/aclex-*:${TAG}）..."
if docker compose pull "${SERVICES[@]}"; then
  echo "[Aclex] 预构建镜像拉取完成。"
  exit 0
fi

echo "[Aclex] 预构建镜像拉取失败，回退本地构建（首次发布前或网络受限时属正常）。"
build_local
