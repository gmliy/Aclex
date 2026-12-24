#!/usr/bin/env bash
# Aclex Global Management CLI (/usr/local/bin/aclex)

set -Eeuo pipefail

ACLEX_DIR="${ACLEX_INSTALL_DIR:-/root/aclex}"
if [[ ! -f "${ACLEX_DIR}/compose.yaml" ]]; then
  SCRIPT_DIR="$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/.." && pwd)"
  if [[ -f "${SCRIPT_DIR}/compose.yaml" ]]; then
    ACLEX_DIR="$SCRIPT_DIR"
  fi
fi

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
CYAN='\033[0;36m'
BOLD='\033[1m'
NC='\033[0m'

load_env() {
  if [[ -f "${ACLEX_DIR}/.env" ]]; then
    # Parse .env as data only; never source it (values may contain $(...)).
    # shellcheck disable=SC1091
    source "${ACLEX_DIR}/scripts/lib-env.sh"
    load_env_file "${ACLEX_DIR}/.env"
  fi
}

# Map legacy 9-container service names to the consolidated 7-container services
# so existing muscle memory (e.g. `aclex logs media-worker`) keeps working.
resolve_service_args() {
  RESOLVED_SERVICES=()
  local arg
  for arg in "$@"; do
    case "$arg" in
      scheduler)
        echo -e "${YELLOW}[INFO] scheduler 已合并进 api 容器，自动定位到 api。${NC}" >&2
        RESOLVED_SERVICES+=("api")
        ;;
      media-worker)
        echo -e "${YELLOW}[INFO] media-worker 已合并进 parser 容器，自动定位到 parser。${NC}" >&2
        RESOLVED_SERVICES+=("parser")
        ;;
      *)
        RESOLVED_SERVICES+=("$arg")
        ;;
    esac
  done
}

cmd_help() {
  cat <<'EOF'
Aclex 管理命令 (aclex)

用法:
  aclex status              查看所有容器运行状态与健康检查
  aclex stats [--once]      实时查看容器 CPU / 内存占用（--once 仅输出一次快照）
  aclex info                查看访问地址、管理员账号与快捷指令接口信息
  aclex version             查看当前程序版本、运行中 API 版本与镜像标签
  aclex doctor              一键自检（容器、权限、磁盘、健康接口、Nginx、OpenList 网络）
  aclex logs [service]      实时查看服务日志（默认全部；可选 api/web/parser/recorder/postgres/redis）
  aclex start               启动所有服务（自动清理旧版孤儿容器）
  aclex stop                停止所有服务
  aclex restart [service]   重启全部或指定服务
  aclex update              拉取最新代码与预构建镜像并滚动更新
  aclex backup              备份 PostgreSQL 数据库与配置
  aclex restore [dir]       列出可用备份或恢复指定备份目录（如 backups/20261217-120000）
  aclex openlist [name]     检查并将 OpenList 容器接入 aclex_default 网络（默认 openlist）
  aclex clean               安全清理悬空 Docker 镜像以释放磁盘空间（不影响数据卷）
  aclex cert                检查并手动触发 SSL 证书续期
  aclex apikey [name] [save_to] [save_dir]  创建仅解析 API Key（苹果快捷指令用；save_to: none/local/openlist/r2/s3/default，留空跟随后台自动保存位置）
  aclex install             重新运行交互式安装/配置向导（修改域名、证书或配置）
  aclex health              执行健康检查脚本
  aclex help                显示此帮助信息
EOF
}

cmd_info() {
  load_env
  local domain=""
  if [[ -n "${CORS_ALLOWED_ORIGINS:-}" ]]; then
    domain="$(echo "$CORS_ALLOWED_ORIGINS" | tr ',' '\n' | grep -E '^https?://' | grep -v 'localhost' | grep -v '127\.0\.0\.1' | head -n 1 || true)"
  fi
  local web_port="${WEB_PORT:-3000}"
  local api_port="${API_PORT:-8080}"

  echo -e "${BOLD}${CYAN}================ Aclex 服务信息 ================${NC}"
  echo -e "安装目录      : ${ACLEX_DIR}"
  if [[ -n "$domain" ]]; then
    echo -e "Web 控制台    : ${GREEN}${domain}${NC}"
    echo -e "快捷指令 API  : ${GREEN}${domain}/api/v1/parser/auto${NC}"
  else
    echo -e "Web 控制台    : ${GREEN}http://127.0.0.1:${web_port}${NC}"
    echo -e "API 地址      : ${GREEN}http://127.0.0.1:${api_port}${NC}"
  fi
  echo -e "管理员邮箱    : ${ADMIN_EMAIL:-admin@aclex.local}"
  echo -e "管理员用户名  : ${ADMIN_USERNAME:-admin}"
  echo -e "配置文件      : ${ACLEX_DIR}/.env"
  echo -e "媒体存储目录  : ${ACLEX_DIR}/storage"
  echo -e "${BOLD}${CYAN}===================================================${NC}"
  echo -e "提示: 查看完整管理员密码可执行: ${YELLOW}grep '^ADMIN_PASSWORD=' ${ACLEX_DIR}/.env${NC}"
  echo -e "提示: 生成新快捷指令 API Key 可执行: ${YELLOW}aclex apikey${NC}"
}

cmd_version() {
  load_env
  local api_port="${API_PORT:-8080}"
  local git_commit="unknown"
  local git_branch="unknown"
  if [[ -d "${ACLEX_DIR}/.git" ]] && command -v git >/dev/null 2>&1; then
    git_commit="$(git -C "$ACLEX_DIR" rev-parse --short HEAD 2>/dev/null || echo unknown)"
    git_branch="$(git -C "$ACLEX_DIR" rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)"
  fi

  local live_ver="unreachable"
  local health_json
  health_json="$(curl -fsS --max-time 3 "http://127.0.0.1:${api_port}/api/v1/system/health" 2>/dev/null || true)"
  if [[ -n "$health_json" ]]; then
    live_ver="$(python3 -c 'import json,sys
try:
    d=json.loads(sys.stdin.read())
    print(d.get("data",{}).get("version","unknown"))
except Exception:
    print("unknown")' <<< "$health_json")"
  fi

  echo -e "${BOLD}${CYAN}Aclex 版本信息${NC}"
  echo -e "  运行中 API 版本 : ${GREEN}${live_ver}${NC}"
  echo -e "  配置 APP_VERSION: ${APP_VERSION:-0.2.0}"
  echo -e "  镜像标签 TAG    : ${ACLEX_TAG:-latest}"
  echo -e "  Git 分支 / 提交 : ${git_branch} (${git_commit})"
  echo -e "  安装目录        : ${ACLEX_DIR}"
}

cmd_stats() {
  local extra_args=()
  if [[ "${1:-}" == "--once" || "${1:-}" == "--no-stream" || "${1:-}" == "-1" ]]; then
    extra_args+=(--no-stream)
  fi
  local cids=()
  mapfile -t cids < <(docker compose ps -q 2>/dev/null || true)
  if [[ ${#cids[@]} -eq 0 ]]; then
    echo -e "${YELLOW}[WARN] 当前没有运行中的 Aclex 容器。${NC}"
    exit 1
  fi
  docker stats "${extra_args[@]}" --format "table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}\t{{.NetIO}}\t{{.PIDs}}" "${cids[@]}"
}

cmd_openlist() {
  local target="${1:-openlist}"
  local net="aclex_default"

  if ! docker network inspect "$net" >/dev/null 2>&1; then
    echo -e "${RED}[ERROR] 未找到 Docker 网络 ${net}，请先执行 aclex start 启动服务。${NC}" >&2
    exit 1
  fi
  if ! docker container inspect "$target" >/dev/null 2>&1; then
    echo -e "${YELLOW}[WARN] 未找到名为 '${target}' 的容器。如容器名不同，请指定：aclex openlist <容器名>${NC}" >&2
    exit 1
  fi

  local attached
  attached="$(docker inspect -f '{{range $k, $_ := .NetworkSettings.Networks}}{{println $k}}{{end}}' "$target" 2>/dev/null | grep -Fx "$net" || true)"
  if [[ -n "$attached" ]]; then
    echo -e "${GREEN}[OK] 容器 '${target}' 已接入 ${net} 网络（Aclex 内网地址：http://${target}:5244）。${NC}"
    return 0
  fi

  echo -e "${CYAN}[INFO] 正在将容器 '${target}' 接入 ${net} 网络...${NC}"
  docker network connect "$net" "$target"
  echo -e "${GREEN}[OK] 接入成功！现在可在后台「系统设置 -> 存储」使用 http://${target}:5244 连接 OpenList。${NC}"
}

cmd_restore() {
  local target="${1:-}"
  if [[ -z "$target" ]]; then
    echo -e "${BOLD}${CYAN}可用数据库备份列表 (${ACLEX_DIR}/backups)：${NC}"
    if [[ -d "${ACLEX_DIR}/backups" ]] && ls -1 "${ACLEX_DIR}/backups" >/dev/null 2>&1; then
      ls -1t "${ACLEX_DIR}/backups" | sed 's/^/  backups\//'
    else
      echo "  (暂无备份，可先执行 aclex backup 创建)"
    fi
    echo ""
    echo -e "恢复用法: ${YELLOW}aclex restore backups/<时间戳目录>${NC}"
    return 0
  fi
  if [[ ! -d "$target" && -d "${ACLEX_DIR}/backups/${target}" ]]; then
    target="backups/${target}"
  fi
  bash ./scripts/restore.sh "$target"
}

cmd_clean() {
  echo -e "${CYAN}[INFO] 正在清理悬空（dangling）Docker 镜像（不会删除任何数据卷或正在使用的镜像）...${NC}"
  docker image prune -f
  echo -e "${GREEN}[OK] 清理完成。当前磁盘占用：${NC}"
  df -h "${ACLEX_DIR}/storage" 2>/dev/null || df -h /
}

cmd_doctor() {
  load_env
  local issues=0
  local api_port="${API_PORT:-8080}"
  local web_port="${WEB_PORT:-3000}"

  pass() { echo -e "  ${GREEN}✔${NC} $*"; }
  warn_item() { echo -e "  ${YELLOW}▲${NC} $*"; issues=$((issues + 1)); }
  fail_item() { echo -e "  ${RED}✖${NC} $*"; issues=$((issues + 1)); }

  echo -e "${BOLD}${CYAN}================ Aclex 环境自检 ================${NC}"

  # 1. Docker & Compose
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
    pass "Docker 与 Docker Compose 可用 ($(docker compose version --short 2>/dev/null || echo ok))"
  else
    fail_item "Docker 或 Docker Compose 不可用"
  fi

  # 2. .env permissions & required keys
  if [[ -f "${ACLEX_DIR}/.env" ]]; then
    local perm
    perm="$(stat -c '%a' "${ACLEX_DIR}/.env" 2>/dev/null || echo '')"
    if [[ "$perm" == "600" || "$perm" == "400" ]]; then
      pass ".env 存在且权限安全 (${perm})"
    else
      warn_item ".env 权限为 ${perm:-未知}，建议收紧为 600（chmod 600 ${ACLEX_DIR}/.env）"
    fi
    local missing_keys=()
    for k in POSTGRES_PASSWORD REDIS_PASSWORD JWT_SECRET CREDENTIAL_ENCRYPTION_KEY INTERNAL_SERVICE_TOKEN ADMIN_PASSWORD; do
      [[ -z "${!k:-}" ]] && missing_keys+=("$k")
    done
    if [[ ${#missing_keys[@]} -eq 0 ]]; then
      pass "核心密钥配置完整"
    else
      fail_item ".env 缺少必要配置: ${missing_keys[*]}"
    fi
  else
    fail_item "未找到 ${ACLEX_DIR}/.env"
  fi

  # 3. storage ownership & disk space
  if [[ -d "${ACLEX_DIR}/storage" ]]; then
    local owner
    owner="$(stat -c '%u:%g' "${ACLEX_DIR}/storage" 2>/dev/null || echo '')"
    if [[ "$owner" == "10001:10001" ]]; then
      pass "storage 目录权限正确 (10001:10001)"
    else
      warn_item "storage 目录属主为 ${owner:-未知}，应为 10001:10001（可执行 chown -R 10001:10001 ${ACLEX_DIR}/storage）"
    fi
    local disk_pct
    disk_pct="$(df -P "${ACLEX_DIR}/storage" | awk 'NR==2 {gsub(/%/,"",$5); print $5}')"
    local disk_avail
    disk_avail="$(df -h "${ACLEX_DIR}/storage" | awk 'NR==2 {print $4}')"
    if [[ -n "$disk_pct" && "$disk_pct" -ge 90 ]]; then
      warn_item "磁盘使用率偏高 (${disk_pct}%，可用 ${disk_avail})，建议清理或执行 aclex clean"
    else
      pass "磁盘空间充足（已用 ${disk_pct:-?}%，可用 ${disk_avail:-?}）"
    fi
  else
    warn_item "未找到 ${ACLEX_DIR}/storage 目录"
  fi

  # 4. Containers status & orphan check
  local running_cnt total_cnt
  running_cnt="$(docker compose ps --status running -q 2>/dev/null | wc -l | tr -d ' ')"
  total_cnt="$(docker compose config --services 2>/dev/null | wc -l | tr -d ' ')"
  if [[ "$running_cnt" -eq "$total_cnt" && "$total_cnt" -gt 0 ]]; then
    pass "核心容器全部运行中 (${running_cnt}/${total_cnt})"
  else
    fail_item "容器运行数量异常 (${running_cnt}/${total_cnt})，请执行 aclex status 查看"
  fi

  local orphans
  orphans="$(docker ps -a --filter 'label=com.docker.compose.project=aclex' --format '{{.Names}}' 2>/dev/null | grep -E 'aclex-(scheduler|media-worker)-' || true)"
  if [[ -n "$orphans" ]]; then
    warn_item "检测到旧版已合并的遗留容器 (${orphans//$'\n'/, })，执行 aclex start 可自动清理"
  fi

  # 5. API & Web health
  local health_resp
  health_resp="$(curl -fsS --max-time 4 "http://127.0.0.1:${api_port}/api/v1/system/health" 2>/dev/null || true)"
  if [[ -n "$health_resp" ]] && grep -q '"status":"healthy"' <<< "$health_resp"; then
    pass "本机 API 健康检查通过 (127.0.0.1:${api_port})"
  else
    fail_item "本机 API 健康检查失败 (127.0.0.1:${api_port})"
  fi

  if curl -fsSI --max-time 4 "http://127.0.0.1:${web_port}/" >/dev/null 2>&1; then
    pass "本机 Web 控制台响应正常 (127.0.0.1:${web_port})"
  else
    fail_item "本机 Web 控制台无响应 (127.0.0.1:${web_port})"
  fi

  # 6. Optional Nginx check
  if command -v nginx >/dev/null 2>&1; then
    if nginx -t >/dev/null 2>&1; then
      pass "Nginx 配置语法正常"
    else
      warn_item "Nginx 配置校验失败，请执行 nginx -t 检查"
    fi
  fi

  # 7. Optional OpenList network attachment check
  if docker container inspect openlist >/dev/null 2>&1; then
    if docker inspect -f '{{range $k, $_ := .NetworkSettings.Networks}}{{println $k}}{{end}}' openlist 2>/dev/null | grep -Fxq "aclex_default"; then
      pass "OpenList 容器已接入 aclex_default 网络"
    else
      warn_item "检测到 openlist 容器但未接入 aclex_default 网络，可执行 aclex openlist 一键连接"
    fi
  fi

  echo -e "${BOLD}${CYAN}===================================================${NC}"
  if [[ "$issues" -eq 0 ]]; then
    echo -e "${GREEN}自检全部通过，当前系统状态健康！${NC}"
  else
    echo -e "${YELLOW}自检发现 ${issues} 项需要关注，请按上述提示排查。${NC}"
    return 1
  fi
}

cmd_apikey() {
  load_env
  local key_name="${1:-iOS-Shortcuts-$(date +%Y%m%d)}"
  local save_to="${2:-}"
  local save_dir="${3:-}"
  local api_port="${API_PORT:-8080}"
  local api_base="http://127.0.0.1:${api_port}"

  if [[ -z "${ADMIN_PASSWORD:-}" ]]; then
    echo -e "${RED}[ERROR] 未在 ${ACLEX_DIR}/.env 中找到 ADMIN_PASSWORD。${NC}" >&2
    exit 1
  fi
  local login_id="${ADMIN_EMAIL:-${ADMIN_USERNAME:-admin}}"

  local login_resp token
  login_resp="$(curl -fsS -X POST "${api_base}/api/v1/auth/login" \
    -H "Content-Type: application/json" \
    -d "$(python3 -c 'import json,sys; print(json.dumps({"email":sys.argv[1],"password":sys.argv[2]}))' "$login_id" "$ADMIN_PASSWORD")" 2>/dev/null || true)"

  token="$(python3 -c 'import json,sys
try:
    d=json.loads(sys.stdin.read())
    print(d.get("data",{}).get("access_token",""))
except Exception:
    pass' <<< "$login_resp")"

  if [[ -z "$token" ]]; then
    echo -e "${RED}[ERROR] 自动登录失败，请确认 Aclex API 正在运行，或登录 Web 后台 -> 系统设置 -> API 密钥管理手动创建。${NC}" >&2
    exit 1
  fi

  local key_resp raw_key
  key_resp="$(curl -fsS -X POST "${api_base}/api/v1/auth/api-keys" \
    -H "Content-Type: application/json" \
    -H "Authorization: Bearer ${token}" \
    -d "$(python3 -c 'import json,sys; print(json.dumps({"name":sys.argv[1],"scopes":["parse"],"save_to":sys.argv[2],"save_dir":sys.argv[3],"rate_limit_per_min":0}))' "$key_name" "$save_to" "$save_dir")" 2>/dev/null || true)"

  raw_key="$(python3 -c 'import json,sys
try:
    d=json.loads(sys.stdin.read())
    print(d.get("data",{}).get("api_key",""))
except Exception:
    pass' <<< "$key_resp")"

  if [[ -z "$raw_key" ]]; then
    echo -e "${RED}[ERROR] 创建 API Key 失败: ${key_resp}${NC}" >&2
    exit 1
  fi

  echo -e "${GREEN}[OK] 已成功创建 API Key（仅显示一次，请立即保存）：${NC}"
  echo -e "名称    : ${BOLD}${key_name}${NC}"
  echo -e "类型    : 仅解析（快捷指令）"
  echo -e "保存位置: ${save_to:-跟随后台自动保存位置}${save_dir:+ ${save_dir}}"
  echo -e "API Key : ${BOLD}${CYAN}${raw_key}${NC}"
}

cmd_cert() {
  if ! command -v certbot >/dev/null 2>&1; then
    echo -e "${YELLOW}[WARN] 本机未安装 certbot。${NC}"
    exit 1
  fi
  echo -e "${CYAN}[INFO] 当前证书列表：${NC}"
  certbot certificates || true
  echo -e "${CYAN}[INFO] 正在尝试续期证书并重载 Nginx...${NC}"
  certbot renew --deploy-hook "systemctl reload nginx" || true
}

cmd_update() {
  cd "$ACLEX_DIR"
  if [[ -d .git ]]; then
    echo -e "${CYAN}[INFO] 正在从远程仓库拉取最新代码...${NC}"
    git fetch --all --prune
    git pull --ff-only || {
      echo -e "${YELLOW}[WARN] 检测到本地修改，更新已中止（未丢弃任何修改）。请先 git stash 备份或手动处理冲突后重试。${NC}"
      exit 1
    }
  fi
  chmod +x setup.sh install.sh scripts/*.sh 2>/dev/null || true
  bash ./scripts/update.sh
  # If a local OpenList container exists, keep it connected to aclex_default
  if docker container inspect openlist >/dev/null 2>&1; then
    cmd_openlist openlist >/dev/null 2>&1 || true
  fi
}

cd "$ACLEX_DIR"
subcmd="${1:-help}"
shift || true

case "$subcmd" in
  status)
    docker compose ps
    echo ""
    bash ./scripts/health-check.sh || true
    ;;
  stats)
    cmd_stats "$@"
    ;;
  info)
    cmd_info
    ;;
  version|-v|--version)
    cmd_version
    ;;
  doctor)
    cmd_doctor
    ;;
  logs)
    if [[ $# -gt 0 ]]; then
      resolve_service_args "$@"
      docker compose logs -f --tail=150 "${RESOLVED_SERVICES[@]}"
    else
      docker compose logs -f --tail=100
    fi
    ;;
  start)
    bash ./scripts/start.sh
    ;;
  stop)
    bash ./scripts/stop.sh
    ;;
  restart)
    if [[ $# -gt 0 ]]; then
      resolve_service_args "$@"
      docker compose restart "${RESOLVED_SERVICES[@]}"
    else
      docker compose restart
    fi
    ;;
  update)
    cmd_update
    ;;
  backup)
    bash ./scripts/backup.sh
    ;;
  restore)
    cmd_restore "$@"
    ;;
  openlist)
    cmd_openlist "$@"
    ;;
  clean)
    cmd_clean
    ;;
  cert)
    cmd_cert
    ;;
  apikey)
    cmd_apikey "$@"
    ;;
  install)
    exec bash ./install.sh "$@"
    ;;
  health)
    bash ./scripts/health-check.sh
    ;;
  help|-h|--help)
    cmd_help
    ;;
  *)
    echo -e "${RED}未知命令: ${subcmd}${NC}" >&2
    cmd_help
    exit 1
    ;;
esac
