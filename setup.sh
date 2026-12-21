#!/usr/bin/env bash
# Aclex One-Line Bootstrap Script
# 拉取 gmliy/Aclex 仓库并启动交互式生产安装向导
# 说明：默认拉取 main 分支最新代码（HTTPS 传输，无额外签名校验）。
# 想固定版本时设置 ACLEX_BRANCH=<标签名> 再运行。

set -Eeuo pipefail

REPO_URL="${ACLEX_REPO_URL:-https://github.com/gmliy/Aclex.git}"
BRANCH="${ACLEX_BRANCH:-main}"
INSTALL_DIR="${ACLEX_INSTALL_DIR:-/root/aclex}"

if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  if command -v sudo >/dev/null 2>&1; then
    exec sudo -E bash "$0" "$@"
  else
    echo "错误: 请使用 root 用户运行（或先安装 sudo）。" >&2
    exit 1
  fi
fi

install_base_deps() {
  if command -v git >/dev/null 2>&1 && command -v curl >/dev/null 2>&1; then
    return 0
  fi
  echo "[INFO] 正在安装基础拉取依赖 (git, curl, ca-certificates)..."
  if command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends git curl ca-certificates
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y git curl ca-certificates
  elif command -v yum >/dev/null 2>&1; then
    yum install -y git curl ca-certificates
  else
    echo "错误: 未检测到受支持的包管理器，请手动安装 git 与 curl 后重试。" >&2
    exit 1
  fi
}

install_base_deps

if [[ -d "${INSTALL_DIR}/.git" ]]; then
  echo "[INFO] 检测到已有仓库 ${INSTALL_DIR}，正在拉取最新代码（保留 .env / storage / backups）..."
  # Never silently discard local changes: stash tracked edits and
  # untracked files first (ignored files like .env/storage stay put),
  # and tell the user exactly how to get them back. Mode-only changes
  # from the installer's chmod +x do not count as local edits.
  if [[ -n "$(git -C "$INSTALL_DIR" -c core.fileMode=false status --porcelain)" ]]; then
    STASH_MSG="aclex-setup-backup-$(date +%Y%m%d-%H%M%S)"
    echo "[WARN] 检测到本地修改，先备份到 git stash（${STASH_MSG}）再更新，不会直接丢弃："
    git -C "$INSTALL_DIR" -c core.fileMode=false status --short
    if ! git -C "$INSTALL_DIR" stash push --include-untracked -m "$STASH_MSG"; then
      echo "错误: 本地修改备份（git stash）失败，已中止更新，仓库未做任何改动。" >&2
      echo "请手动处理 ${INSTALL_DIR} 的本地修改后重新运行。" >&2
      exit 1
    fi
    echo "[INFO] 本地修改已备份。恢复方法：git -C ${INSTALL_DIR} stash list 查看，git -C ${INSTALL_DIR} stash pop 恢复（可能需手动解冲突）。"
  fi
  git -C "$INSTALL_DIR" fetch --all --tags --prune
  if git -C "$INSTALL_DIR" rev-parse --verify --quiet "refs/remotes/origin/${BRANCH}" >/dev/null; then
    git -C "$INSTALL_DIR" checkout -B "$BRANCH" "origin/${BRANCH}"
    git -C "$INSTALL_DIR" reset --hard "origin/${BRANCH}"
  elif git -C "$INSTALL_DIR" rev-parse --verify --quiet "refs/tags/${BRANCH}" >/dev/null; then
    git -C "$INSTALL_DIR" checkout --detach "refs/tags/${BRANCH}"
  else
    echo "错误: 远程仓库中未找到分支或标签 ${BRANCH}。" >&2
    exit 1
  fi
else
  if [[ -d "$INSTALL_DIR" ]] && [[ -n "$(ls -A "$INSTALL_DIR" 2>/dev/null || true)" ]]; then
    BACKUP_DIR="${INSTALL_DIR}.bak.$(date +%Y%m%d-%H%M%S)"
    echo "[WARN] 目录 ${INSTALL_DIR} 已存在非 Git 文件，已安全备份至 ${BACKUP_DIR}"
    mv "$INSTALL_DIR" "$BACKUP_DIR"
  fi
  echo "[INFO] 正在克隆仓库 ${REPO_URL} (分支: ${BRANCH}) -> ${INSTALL_DIR} ..."
  git clone --depth 1 --branch "$BRANCH" "$REPO_URL" "$INSTALL_DIR"
fi

chmod +x "${INSTALL_DIR}/setup.sh" "${INSTALL_DIR}/install.sh" "${INSTALL_DIR}/scripts/"*.sh 2>/dev/null || true

cd "$INSTALL_DIR"
if [[ -r /dev/tty && -w /dev/tty ]]; then
  exec bash "${INSTALL_DIR}/install.sh" "$@" < /dev/tty
else
  exec bash "${INSTALL_DIR}/install.sh" "$@"
fi
