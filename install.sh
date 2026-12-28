#!/usr/bin/env bash
# Aclex Production Interactive Installer
# 支持全新服务器一键安装：Docker / Docker Compose、Nginx 反向代理、Let's Encrypt 证书申请（HTTP-01 / Cloudflare DNS-01 / 已有证书 / 纯 HTTP）、
# 自动生成安全密钥、启动全套容器、可选生成苹果快捷指令 API Key 与全局 aclex 命令。

set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT_DIR"

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
BOLD='\033[1m'
NC='\033[0m'

info()  { echo -e "${CYAN}[INFO]${NC} $*"; }
ok()    { echo -e "${GREEN}[OK]${NC} $*"; }
warn()  { echo -e "${YELLOW}[WARN]${NC} $*"; }
err()   { echo -e "${RED}[ERROR]${NC} $*" >&2; }

if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  if command -v sudo >/dev/null 2>&1; then
    exec sudo -E bash "$0" "$@"
  else
    err "请使用 root 用户运行此安装脚本（或先安装 sudo）。"
    exit 1
  fi
fi

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------
rand_hex() {
  local bytes="${1:-32}"
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex "$bytes"
  else
    head -c "$bytes" /dev/urandom | od -An -tx1 | tr -d ' \n'
  fi
}

rand_pass() {
  local len="${1:-20}"
  # Alphanumeric safe password (no shell/URL-breaking chars)
  python3 -c 'import secrets, string, sys
alphabet = string.ascii_letters + string.digits
print("".join(secrets.choice(alphabet) for _ in range(int(sys.argv[1]))))' "$len" 2>/dev/null \
    || rand_hex 16 | cut -c1-"$len"
}

detect_public_ip() {
  local v4="" v6=""
  v4="$(curl -4 -fsS --max-time 4 https://api.ipify.org 2>/dev/null || curl -4 -fsS --max-time 4 https://ifconfig.me 2>/dev/null || true)"
  v6="$(curl -6 -fsS --max-time 4 https://api64.ipify.org 2>/dev/null || true)"
  PUBLIC_IPV4="$v4"
  PUBLIC_IPV6="$v6"
}

set_env_kv() {
  local file="$1"
  local key="$2"
  local val="$3"
  python3 - "$file" "$key" "$val" <<'PY'
import sys, pathlib
p = pathlib.Path(sys.argv[1])
key = sys.argv[2]
val = sys.argv[3]
lines = p.read_text(encoding="utf-8").splitlines() if p.exists() else []
out = []
found = False
for line in lines:
    if line.startswith(f"{key}="):
        out.append(f"{key}={val}")
        found = True
    else:
        out.append(line)
if not found:
    out.append(f"{key}={val}")
p.write_text("\n".join(out) + "\n", encoding="utf-8")
PY
}

get_env_kv() {
  local file="$1"
  local key="$2"
  if [[ -f "$file" ]]; then
    grep -E "^${key}=" "$file" | head -n 1 | cut -d'=' -f2- || true
  fi
}

# Strict FQDN check. The domain ends up in Nginx server_name, file paths
# (/etc/nginx/sites-available/<domain>, /etc/letsencrypt/live/<domain>)
# and certbot arguments, so anything with slashes, spaces, shell or
# Nginx metacharacters must be rejected before it is used anywhere.
validate_domain() {
  local domain="$1"
  [[ ${#domain} -ge 4 && ${#domain} -le 253 ]] || return 1
  [[ "$domain" =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$ ]] || return 1
  # Final label (TLD) must be alphabetic and at least 2 chars
  local tld="${domain##*.}"
  [[ "$tld" =~ ^[a-z]{2,}$ ]]
}

validate_ipv4() {
  local ip="$1"
  [[ "$ip" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || return 1
  local octet
  local IFS='.'
  for octet in $ip; do
    [[ "$octet" -le 255 ]] || return 1
  done
  return 0
}

# Back up an existing file before overwriting it, unless it is one this
# installer generated earlier (contains the Aclex marker). Prints the
# backup path on stdout, empty when no backup was needed.
# Usage: BACKUP_PATH="$(backup_foreign_file /path/to/file)"
backup_foreign_file() {
  local path="$1"
  if [[ -e "$path" || -L "$path" ]]; then
    if [[ -f "$path" ]] && grep -q "Aclex" "$path" 2>/dev/null; then
      return 0
    fi
    local backup="${path}.bak.$(date +%Y%m%d-%H%M%S)"
    cp -a "$path" "$backup"
    warn "已备份原有文件 ${path} -> ${backup}" >&2
    echo "$backup"
  fi
}

# 生成全新 .env 前的安全闸门：已有数据库卷或 storage 数据时，新生成的
# POSTGRES_PASSWORD 连不上旧数据库、新 CREDENTIAL_ENCRYPTION_KEY 解不开
# 已保存的平台 Cookie。必须手动输入 RESET 才继续，否则中止且不动 .env。
# 本函数只警告和确认，绝不删除任何数据卷或文件。
confirm_env_reset_if_existing_data() {
  local found=()
  if command -v docker >/dev/null 2>&1; then
    local vol
    while IFS= read -r vol; do
      [[ -n "$vol" ]] && found+=("Docker 数据卷 ${vol}")
    done < <(docker volume ls --format '{{.Name}}' 2>/dev/null | grep -E '^aclex_(pg_data|redis_data)$' || true)
  fi
  if [[ -d storage ]] && [[ -n "$(find storage -type f ! -name '.gitkeep' -print -quit 2>/dev/null)" ]]; then
    found+=("storage/ 目录中已有媒体文件")
  fi
  if [[ ${#found[@]} -eq 0 ]]; then
    return 0
  fi

  echo ""
  warn "检测到已有部署数据："
  local item
  for item in "${found[@]}"; do
    echo -e "  ${YELLOW}- ${item}${NC}"
  done
  echo -e "${RED}${BOLD}警告：生成全新 .env 会换掉全部密钥，与已有数据不兼容：${NC}"
  echo "  1) 新 POSTGRES_PASSWORD 与旧数据库卷里的密码不一致，api/scheduler/recorder 将连不上旧数据库，服务无法启动；"
  echo "  2) 新 CREDENTIAL_ENCRYPTION_KEY 解不开数据库里已加密保存的平台 Cookie/凭据，全部失效，需要重新录入；"
  echo "  3) 新 JWT_SECRET 会让现有登录状态全部失效。"
  echo "如果只是升级或重新部署，请中止并重新运行、选择保留现有 .env（回车即默认保留）。"
  echo "如果确实要全新开始，请先自行备份，再手动删除旧数据卷（docker compose down -v）和 storage 内容；本脚本不会自动删除任何数据。"
  echo ""
  local reset_confirm=""
  read -r -p "确认放弃旧数据、继续生成全新 .env？请输入 RESET 继续，其他任意输入中止: " reset_confirm || reset_confirm=""
  if [[ "$reset_confirm" != "RESET" ]]; then
    err "已中止安装，.env 未做任何改动。请重新运行并选择保留现有 .env。"
    exit 1
  fi
  warn "已确认重置：将生成全新密钥，旧数据库与已存 Cookie 将不可用（旧 .env 会先备份）。"
}

# ---------------------------------------------------------------------------
# Step 1: System Prerequisites (curl, openssl, python3, Docker, Compose)
# ---------------------------------------------------------------------------
install_base_tools() {
  info "检查基础系统工具..."
  if command -v apt-get >/dev/null 2>&1; then
    local missing=()
    for cmd in curl openssl python3 ca-certificates gnupg; do
      if ! command -v "$cmd" >/dev/null 2>&1 && ! dpkg -s "$cmd" >/dev/null 2>&1; then
        missing+=("$cmd")
      fi
    done
    if [[ ${#missing[@]} -gt 0 ]]; then
      apt-get update -qq
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends curl openssl python3 ca-certificates gnupg lsb-release dnsutils
    fi
  fi
}

install_docker_if_needed() {
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
    ok "已检测到 Docker 与 Docker Compose 插件：$(docker --version)"
    systemctl enable --now docker >/dev/null 2>&1 || true
    return 0
  fi

  warn "未检测到完整的 Docker 或 Docker Compose 插件，正在自动安装..."
  if command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl gnupg
    install -m 0755 -d /etc/apt/keyrings
    # shellcheck disable=SC1091
    source /etc/os-release
    local distro="${ID:-ubuntu}"
    local codename="${VERSION_CODENAME:-noble}"
    if [[ "$distro" != "ubuntu" && "$distro" != "debian" ]]; then
      distro="debian"
    fi
    if [[ ! -f /etc/apt/keyrings/docker.asc ]]; then
      curl -fsSL "https://download.docker.com/linux/${distro}/gpg" -o /etc/apt/keyrings/docker.asc
      chmod a+r /etc/apt/keyrings/docker.asc
    fi
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${distro} ${codename} stable" \
      > /etc/apt/sources.list.d/docker.list
    apt-get update -qq
    if ! DEBIAN_FRONTEND=noninteractive apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; then
      warn "官方源安装失败，尝试使用 get.docker.com 官方脚本..."
      curl -fsSL https://get.docker.com | sh
    fi
  else
    curl -fsSL https://get.docker.com | sh
  fi

  systemctl enable --now docker >/dev/null 2>&1 || true
  if ! command -v docker >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
    err "Docker 或 Docker Compose 安装失败，请手动安装后重新运行本脚本。"
    exit 1
  fi
  ok "Docker 与 Docker Compose 安装完成！"
}

install_nginx_if_needed() {
  if command -v nginx >/dev/null 2>&1; then
    ok "已检测到 Nginx：$(nginx -v 2>&1)"
  else
    info "正在安装 Nginx..."
    if command -v apt-get >/dev/null 2>&1; then
      apt-get update -qq
      DEBIAN_FRONTEND=noninteractive apt-get install -y nginx
    elif command -v dnf >/dev/null 2>&1; then
      dnf install -y nginx
    elif command -v yum >/dev/null 2>&1; then
      yum install -y nginx
    else
      err "无法自动安装 Nginx，请手动安装后重试。"
      exit 1
    fi
  fi
  systemctl enable --now nginx >/dev/null 2>&1 || true
}

install_certbot_if_needed() {
  local need_cf="${1:-false}"
  if ! command -v certbot >/dev/null 2>&1; then
    info "正在安装 Certbot..."
    if command -v apt-get >/dev/null 2>&1; then
      apt-get update -qq
      DEBIAN_FRONTEND=noninteractive apt-get install -y certbot python3-certbot-nginx
    elif command -v dnf >/dev/null 2>&1; then
      dnf install -y certbot python3-certbot-nginx
    else
      err "请手动安装 certbot 后重试。"
      exit 1
    fi
  fi

  if [[ "$need_cf" == "true" ]]; then
    if ! certbot plugins 2>/dev/null | grep -qi cloudflare; then
      info "正在安装 Certbot Cloudflare DNS 插件 (python3-certbot-dns-cloudflare)..."
      if command -v apt-get >/dev/null 2>&1; then
        apt-get update -qq
        DEBIAN_FRONTEND=noninteractive apt-get install -y python3-certbot-dns-cloudflare
      elif command -v dnf >/dev/null 2>&1; then
        dnf install -y python3-certbot-dns-cloudflare
      else
        err "请手动安装 python3-certbot-dns-cloudflare 后重试。"
        exit 1
      fi
    fi
  fi
}

# ---------------------------------------------------------------------------
# Nginx Configuration Writers
# ---------------------------------------------------------------------------
nginx_site_path() {
  local domain="$1"
  if [[ -d /etc/nginx/sites-available && -d /etc/nginx/sites-enabled ]]; then
    echo "/etc/nginx/sites-available/${domain}"
  else
    echo "/etc/nginx/conf.d/${domain}.conf"
  fi
}

enable_nginx_site() {
  local domain="$1"
  local path
  path="$(nginx_site_path "$domain")"
  if [[ -d /etc/nginx/sites-enabled && "$path" == /etc/nginx/sites-available/* ]]; then
    # Preserve a pre-existing enabled entry that is not our symlink
    local enabled="/etc/nginx/sites-enabled/${domain}"
    if [[ ( -e "$enabled" || -L "$enabled" ) && "$(readlink "$enabled" 2>/dev/null || true)" != "$path" ]]; then
      backup_foreign_file "$enabled" >/dev/null
    fi
    ln -sf "$path" "$enabled"
    # Avoid conflict with default site on port 80 if domain uses default
    if [[ -L /etc/nginx/sites-enabled/default && "$domain" != "default" ]]; then
      info "保留现有 Nginx 配置并启用站点：${domain}"
    fi
  fi
}

write_nginx_http_only() {
  local domain="$1"
  local api_port="$2"
  local web_port="$3"
  local path
  path="$(nginx_site_path "$domain")"
  # Back up a pre-existing foreign site file; keep a temp copy of our own
  # previous config so a failed nginx -t can restore it.
  backup_foreign_file "$path" >/dev/null
  local prev_path=""
  if [[ -f "$path" ]]; then
    prev_path="${path}.aclex-prev"
    cp -a "$path" "$prev_path"
  fi
  mkdir -p /var/www/html

  cat > "$path" <<EOF
server {
    listen 80;
    listen [::]:80;
    server_name ${domain};

    client_max_body_size 100m;

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/html;
        default_type "text/plain";
        allow all;
    }

    # SSE task events stream
    location = /api/v1/tasks/stream {
        proxy_pass http://127.0.0.1:${api_port};
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_buffering off;
        proxy_cache off;
        chunked_transfer_encoding on;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }

    # Aclex REST API & zero-disk streaming proxy
    location /api/ {
        proxy_pass http://127.0.0.1:${api_port};
        proxy_http_version 1.1;
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_max_temp_file_size 0;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }

    # Aclex Web Console (served statically from unified API container)
    location / {
        proxy_pass http://127.0.0.1:${api_port};
        proxy_http_version 1.1;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_read_timeout 300s;
    }
}
EOF
  enable_nginx_site "$domain"
  if ! nginx -t; then
    err "Nginx 配置校验失败，未重载 Nginx。"
    if [[ -n "$prev_path" && -f "$prev_path" ]]; then
      cp -a "$prev_path" "$path"
      rm -f "$prev_path"
      err "已恢复之前的 Nginx 站点配置：${path}"
    else
      rm -f "$path"
      err "已删除本次写入的无效配置：${path}"
    fi
    exit 1
  fi
  [[ -n "$prev_path" ]] && rm -f "$prev_path"
  systemctl reload nginx
}

write_nginx_https() {
  local domain="$1"
  local cert_fullchain="$2"
  local cert_privkey="$3"
  local api_port="$4"
  local web_port="$5"
  local path
  path="$(nginx_site_path "$domain")"
  # Back up a pre-existing foreign site file; keep a temp copy of our own
  # previous config so a failed nginx -t can restore it.
  backup_foreign_file "$path" >/dev/null
  local prev_path=""
  if [[ -f "$path" ]]; then
    prev_path="${path}.aclex-prev"
    cp -a "$path" "$prev_path"
  fi
  mkdir -p /var/www/html

  cat > "$path" <<EOF
server {
    listen 80;
    listen [::]:80;
    server_name ${domain};

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/html;
        default_type "text/plain";
        allow all;
    }

    location / {
        return 301 https://\$host\$request_uri;
    }
}

server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name ${domain};

    ssl_certificate ${cert_fullchain};
    ssl_certificate_key ${cert_privkey};
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers HIGH:!aNULL:!MD5;
    ssl_prefer_server_ciphers off;
    ssl_session_timeout 1d;
    ssl_session_cache shared:SSL:10m;
    ssl_session_tickets off;

    add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;
    add_header X-Content-Type-Options "nosniff" always;
    add_header X-Frame-Options "DENY" always;
    add_header Referrer-Policy "strict-origin-when-cross-origin" always;

    client_max_body_size 100m;

    # SSE task events stream
    location = /api/v1/tasks/stream {
        proxy_pass http://127.0.0.1:${api_port};
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_buffering off;
        proxy_cache off;
        chunked_transfer_encoding on;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }

    # Aclex REST API & media streaming/downloads
    location /api/ {
        proxy_pass http://127.0.0.1:${api_port};
        proxy_http_version 1.1;
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_max_temp_file_size 0;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }

    # Aclex Web Console (served statically from unified API container)
    location / {
        proxy_pass http://127.0.0.1:${api_port};
        proxy_http_version 1.1;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_read_timeout 300s;
    }
}
EOF
  enable_nginx_site "$domain"
  if ! nginx -t; then
    err "Nginx 配置校验失败，未重载 Nginx。"
    if [[ -n "$prev_path" && -f "$prev_path" ]]; then
      cp -a "$prev_path" "$path"
      rm -f "$prev_path"
      err "已恢复之前的 Nginx 站点配置：${path}"
    else
      rm -f "$path"
      err "已删除本次写入的无效配置：${path}"
    fi
    exit 1
  fi
  [[ -n "$prev_path" ]] && rm -f "$prev_path"
  systemctl reload nginx
}

setup_cert_autorenew() {
  # Renewal alone is not enough: Nginx keeps serving the old certificate
  # from memory until reloaded. A certbot deploy hook runs after every
  # successful renewal, whichever scheduler (systemd timer or cron)
  # triggers it, so install the hook unconditionally.
  local hook_dir="/etc/letsencrypt/renewal-hooks/deploy"
  mkdir -p "$hook_dir"
  cat > "${hook_dir}/aclex-reload-nginx.sh" <<'HOOK'
#!/bin/sh
# Installed by Aclex installer: reload Nginx after certbot renewal
# so the renewed certificate is actually served.
systemctl reload nginx
HOOK
  chmod +x "${hook_dir}/aclex-reload-nginx.sh"
  ok "已安装证书续期钩子：续期成功后自动重载 Nginx。"

  if systemctl list-unit-files 2>/dev/null | grep -q '^certbot\.timer'; then
    systemctl enable --now certbot.timer >/dev/null 2>&1 || true
    ok "已启用 systemd certbot.timer 自动续期定时器。"
  elif command -v crontab >/dev/null 2>&1; then
    if ! crontab -l 2>/dev/null | grep -q 'certbot renew'; then
      (crontab -l 2>/dev/null || true; echo "15 3 * * * /usr/bin/certbot renew --quiet --deploy-hook 'systemctl reload nginx'") | crontab -
      ok "已添加 certbot 自动续期定时任务（每日 03:15）。"
    fi
  else
    warn "未找到 certbot.timer 或 crontab，证书不会自动续期，请手动配置 certbot renew 定时任务。"
  fi
}

# ---------------------------------------------------------------------------
# Banner
# ---------------------------------------------------------------------------
clear 2>/dev/null || true
echo -e "${BOLD}${CYAN}"
cat <<'EOF'
  __  __          _ _       _   _       _
 |  \/  | ___  __| (_) __ _| | | |_   _| |__
 | |\/| |/ _ \/ _` | |/ _` | |_| | | | | '_ \
 | |  | |  __/ (_| | | (_| |  _  | |_| | |_) |
 |_|  |_|\___|\__,_|_|\__,_|_| |_|\__,_|_.__/
        全栈媒体解析 / 下载 / 直播录制平台 — 交互式安装向导
EOF
echo -e "${NC}"

install_base_tools
install_docker_if_needed
detect_public_ip

echo -e "${BOLD}本机网络检测：${NC}"
echo -e "  公网 IPv4 : ${GREEN}${PUBLIC_IPV4:-未检测到}${NC}"
[[ -n "${PUBLIC_IPV6:-}" ]] && echo -e "  公网 IPv6 : ${GREEN}${PUBLIC_IPV6}${NC}"
echo ""

# ---------------------------------------------------------------------------
# Step 2: Check Existing .env
# ---------------------------------------------------------------------------
REUSE_EXISTING_ENV="false"
if [[ -f .env ]]; then
  warn "检测到当前目录已存在 .env 配置文件！"
  read -r -p "是否保留现有 .env 密钥与数据库密码（仅可选更新域名/证书或重新部署）？[Y/n]: " KEEP_ENV
  KEEP_ENV="${KEEP_ENV:-Y}"
  if [[ "$KEEP_ENV" =~ ^[Yy]$ ]]; then
    REUSE_EXISTING_ENV="true"
  else
    confirm_env_reset_if_existing_data
    cp .env ".env.bak.$(date +%Y%m%d-%H%M%S)"
    ok "已备份旧 .env 文件。"
  fi
else
  # 没有 .env 但留有旧数据卷/storage 时同样危险：新密钥连不上旧数据。
  confirm_env_reset_if_existing_data
fi

# ---------------------------------------------------------------------------
# Step 3: Deployment Mode & Domain / SSL Certificate Interactive Setup
# ---------------------------------------------------------------------------
echo ""
echo -e "${BOLD}==================== 1/4 访问方式与 SSL 证书配置 ====================${NC}"
echo "请选择部署模式："
echo "  [1] 域名 + HTTPS（HTTP-01 自动申请 Let's Encrypt 证书，推荐，支持任意域名商）"
echo "  [2] 域名 + HTTPS（Cloudflare DNS API 自动申请证书，无需开放 80 端口，支持小黄云）"
echo "  [3] 域名 + HTTPS（使用本机已有 SSL 证书路径）"
echo "  [4] 仅 HTTP / 本地端口模式（不申请 SSL 证书，适合内网或已有前置反代）"
echo ""

ACCESS_MODE=""
while [[ ! "$ACCESS_MODE" =~ ^[1-4]$ ]]; do
  read -r -p "请输入选项编号 [1-4]（默认 1）: " ACCESS_MODE
  ACCESS_MODE="${ACCESS_MODE:-1}"
done

DOMAIN=""
CERT_EMAIL=""
CERT_FULLCHAIN=""
CERT_PRIVKEY=""
CF_API_TOKEN=""
USE_NGINX="false"
USE_HTTPS="false"
TRUST_CF="false"
API_PORT="$(get_env_kv .env API_PORT)"
WEB_PORT="$(get_env_kv .env WEB_PORT)"
API_PORT="${API_PORT:-8080}"
WEB_PORT="${WEB_PORT:-3000}"

if [[ "$ACCESS_MODE" =~ ^[1-3]$ ]]; then
  USE_NGINX="true"
  USE_HTTPS="true"
  while true; do
    read -r -p "请输入已解析到本机的域名（例如 media.example.com）: " DOMAIN
    DOMAIN="$(echo "$DOMAIN" | tr '[:upper:]' '[:lower:]' | sed -E 's|^https?://||; s|/.*$||; s|[[:space:]]||g')"
    if validate_domain "$DOMAIN"; then
      break
    fi
    warn "域名格式不正确：${DOMAIN:-（空）}。请输入完整域名，如 media.example.com（不要带端口、路径或下划线）。"
    DOMAIN=""
  done

  if command -v dig >/dev/null 2>&1; then
    RESOLVED_IP="$(dig +short A "$DOMAIN" | tail -n 1 || true)"
    if [[ -n "$RESOLVED_IP" ]]; then
      info "域名 ${DOMAIN} 当前 DNS A 记录解析至：${RESOLVED_IP}"
      if [[ -n "${PUBLIC_IPV4:-}" && "$RESOLVED_IP" != "$PUBLIC_IPV4" ]]; then
        warn "解析 IP (${RESOLVED_IP}) 与本机公网 IPv4 (${PUBLIC_IPV4}) 不一致（若开启了 Cloudflare 小黄云可忽略，建议使用模式 [2]）。"
      fi
    else
      warn "暂未查询到 ${DOMAIN} 的 A 记录，请确认域名已正确解析到本机。"
    fi
  fi

  if [[ "$ACCESS_MODE" == "1" || "$ACCESS_MODE" == "2" ]]; then
    read -r -p "请输入用于 Let's Encrypt 证书通知的邮箱（可留空使用默认）: " CERT_EMAIL
    CERT_EMAIL="${CERT_EMAIL:-admin@${DOMAIN}}"
  fi

  if [[ "$ACCESS_MODE" == "2" ]]; then
    while [[ -z "$CF_API_TOKEN" ]]; do
      read -r -s -p "请输入 Cloudflare API Token（需具备该域名的 Zone:DNS:Edit 权限）: " CF_API_TOKEN
      echo ""
    done
  fi

  if [[ "$ACCESS_MODE" == "3" ]]; then
    while [[ -z "$CERT_FULLCHAIN" || ! -f "$CERT_FULLCHAIN" ]]; do
      read -r -p "请输入证书链文件绝对路径 (fullchain.pem): " CERT_FULLCHAIN
      [[ ! -f "$CERT_FULLCHAIN" ]] && warn "文件不存在：${CERT_FULLCHAIN}"
    done
    while [[ -z "$CERT_PRIVKEY" || ! -f "$CERT_PRIVKEY" ]]; do
      read -r -p "请输入私钥文件绝对路径 (privkey.pem): " CERT_PRIVKEY
      [[ ! -f "$CERT_PRIVKEY" ]] && warn "文件不存在：${CERT_PRIVKEY}"
    done
  fi

  read -r -p "该域名是否经过 Cloudflare CDN（橙色小黄云）代理？[y/N]: " CF_PROXY_ANS
  if [[ "${CF_PROXY_ANS:-N}" =~ ^[Yy]$ ]]; then
    TRUST_CF="true"
  fi
else
  read -r -p "是否仍通过 Nginx 80 端口反向代理（域名或 IP）？[y/N]: " HTTP_NGINX_ANS
  if [[ "${HTTP_NGINX_ANS:-N}" =~ ^[Yy]$ ]]; then
    USE_NGINX="true"
    while true; do
      read -r -p "请输入域名或本机 IP（留空默认 _ 匹配全部）: " DOMAIN
      DOMAIN="$(echo "${DOMAIN:-_}" | tr '[:upper:]' '[:lower:]' | sed -E 's|^https?://||; s|/.*$||; s|[[:space:]]||g')"
      if [[ "$DOMAIN" == "_" ]] || validate_domain "$DOMAIN" || validate_ipv4 "$DOMAIN"; then
        break
      fi
      warn "格式不正确：${DOMAIN}。请输入完整域名、IPv4 地址，或留空使用 _。"
      DOMAIN=""
    done
  fi
fi

# ---------------------------------------------------------------------------
# Step 4: Admin Account & Optional Services
# ---------------------------------------------------------------------------
echo ""
echo -e "${BOLD}==================== 2/4 管理员账户与可选组件 ====================${NC}"

ADMIN_EMAIL_CUR="$(get_env_kv .env ADMIN_EMAIL)"
ADMIN_USER_CUR="$(get_env_kv .env ADMIN_USERNAME)"
ADMIN_PASS_CUR="$(get_env_kv .env ADMIN_PASSWORD)"
# Set when the admin password cannot pass production validation and the
# installer must switch APP_ENV to development so services can start.
APP_ENV_TO_SET=""

# Mirrors ValidateProduction in apps/api/pkg/config/config.go: production
# refuses to start with an admin password shorter than 12 characters or a
# placeholder value. Catch it here instead of after containers are built.
admin_password_weak() {
  [[ ${#1} -lt 12 || "$1" == "admin123456" || "$1" == change_me_* ]]
}

if [[ "$REUSE_EXISTING_ENV" == "true" && -n "$ADMIN_PASS_CUR" ]]; then
  ADMIN_EMAIL="${ADMIN_EMAIL_CUR:-admin@aclex.local}"
  ADMIN_USERNAME="${ADMIN_USER_CUR:-admin}"
  ADMIN_PASSWORD="$ADMIN_PASS_CUR"
  ok "已保留现有管理员配置：${ADMIN_USERNAME} (${ADMIN_EMAIL})"
  if admin_password_weak "$ADMIN_PASSWORD" && [[ "$(get_env_kv .env APP_ENV)" == "production" ]]; then
    APP_ENV_TO_SET="development"
    warn "现有管理员密码不足 12 位，production 模式会拒绝启动；本次将自动把 APP_ENV 改为 development（功能无区别，仅跳过弱密码检查）。"
  fi
else
  read -r -p "管理员邮箱（默认 admin@aclex.local）: " ADMIN_EMAIL
  ADMIN_EMAIL="${ADMIN_EMAIL:-admin@aclex.local}"

  read -r -p "管理员用户名（默认 admin）: " ADMIN_USERNAME
  ADMIN_USERNAME="${ADMIN_USERNAME:-admin}"

  while true; do
    read -r -s -p "管理员密码（至少 12 位；留空将自动生成 20 位高强度随机密码）: " ADMIN_PASSWORD
    echo ""
    if [[ -z "$ADMIN_PASSWORD" ]]; then
      ADMIN_PASSWORD="$(rand_pass 20)"
      ok "已自动生成管理员密码（安装结束时展示）。"
      break
    fi
    if ! admin_password_weak "$ADMIN_PASSWORD"; then
      break
    fi
    warn "该密码不足 12 位（或为占位值），production 模式启动时会拒绝运行，容器将无法启动。"
    echo "请选择：1) 重新输入 12 位以上密码（默认）  2) 保留该密码，自动改用 development 模式启动  3) 自动生成 20 位随机密码"
    read -r -p "输入 1/2/3: " WEAK_PASS_CHOICE || WEAK_PASS_CHOICE="1"
    case "${WEAK_PASS_CHOICE:-1}" in
      2)
        APP_ENV_TO_SET="development"
        warn "已保留短密码，将把 APP_ENV 设为 development（功能无区别，仅跳过弱密码检查；公网后台请注意密码强度）。"
        break
        ;;
      3)
        ADMIN_PASSWORD="$(rand_pass 20)"
        ok "已自动生成管理员密码（安装结束时展示）。"
        break
        ;;
      *)
        ;;
    esac
  done
fi

ENABLE_MONITORING="false"
read -r -p "是否同时部署可选监控套件（Prometheus + Grafana，额外占用约 400MB 内存）？[y/N]: " MON_ANS
if [[ "${MON_ANS:-N}" =~ ^[Yy]$ ]]; then
  ENABLE_MONITORING="true"
fi

CREATE_SHORTCUT_KEY="true"
read -r -p "安装完成后是否自动生成一个 API Key（用于苹果快捷指令一键解析下载）？[Y/n]: " SC_ANS
if [[ "${SC_ANS:-Y}" =~ ^[Nn]$ ]]; then
  CREATE_SHORTCUT_KEY="false"
fi

# ---------------------------------------------------------------------------
# Step 5: Generate / Update .env Configuration
# ---------------------------------------------------------------------------
echo ""
echo -e "${BOLD}==================== 3/4 生成环境配置与申请证书 ====================${NC}"

if [[ "$REUSE_EXISTING_ENV" != "true" || ! -f .env ]]; then
  cp .env.example .env
  chmod 600 .env
  JWT_S="$(rand_hex 32)"
  ENC_K="$(rand_hex 32)"
  PG_P="$(rand_pass 24)"
  RD_P="$(rand_pass 24)"
  INT_T="$(rand_hex 24)"
  GRF_P="$(rand_pass 20)"

  set_env_kv .env JWT_SECRET "$JWT_S"
  set_env_kv .env CREDENTIAL_ENCRYPTION_KEY "$ENC_K"
  set_env_kv .env POSTGRES_PASSWORD "$PG_P"
  set_env_kv .env DATABASE_URL "postgres://aclex:${PG_P}@postgres:5432/aclex?sslmode=disable"
  set_env_kv .env REDIS_PASSWORD "$RD_P"
  set_env_kv .env REDIS_URL "redis://:${RD_P}@redis:6379/0"
  set_env_kv .env INTERNAL_SERVICE_TOKEN "$INT_T"
  set_env_kv .env WEBHOOK_SIGNING_SECRET "$(rand_hex 32)"
  set_env_kv .env GRAFANA_ADMIN_PASSWORD "$GRF_P"
  set_env_kv .env ADMIN_EMAIL "$ADMIN_EMAIL"
  set_env_kv .env ADMIN_USERNAME "$ADMIN_USERNAME"
  set_env_kv .env ADMIN_PASSWORD "$ADMIN_PASSWORD"
  ok "已生成全新高强度加密 .env 配置。"
fi

if [[ -n "$APP_ENV_TO_SET" ]]; then
  set_env_kv .env APP_ENV "$APP_ENV_TO_SET"
fi

set_env_kv .env API_PORT "$API_PORT"
set_env_kv .env WEB_PORT "$WEB_PORT"
set_env_kv .env TRUST_CLOUDFLARE_HEADERS "$TRUST_CF"

if [[ "$USE_NGINX" == "true" ]]; then
  # Same-origin /api proxy via Nginx -> leave NEXT_PUBLIC_API_URL empty
  set_env_kv .env NEXT_PUBLIC_API_URL ""
  set_env_kv .env TRUSTED_PROXY_CIDRS "127.0.0.1,::1,172.16.0.0/12"
  if [[ "$USE_HTTPS" == "true" ]]; then
    set_env_kv .env CORS_ALLOWED_ORIGINS "https://${DOMAIN},http://localhost:${API_PORT}"
  elif [[ "$DOMAIN" != "_" && -n "$DOMAIN" ]]; then
    set_env_kv .env CORS_ALLOWED_ORIGINS "http://${DOMAIN},http://localhost:${API_PORT}"
  else
    set_env_kv .env CORS_ALLOWED_ORIGINS "http://localhost:${API_PORT}"
  fi
else
  # No Nginx: API/Web port binds 127.0.0.1 only (see compose.yaml), so the
  # console is reachable via localhost / SSH tunnel / a front reverse
  # proxy the operator adds themselves — not via the public IP directly.
  set_env_kv .env NEXT_PUBLIC_API_URL ""
  set_env_kv .env TRUSTED_PROXY_CIDRS "127.0.0.1,::1,172.16.0.0/12"
  set_env_kv .env CORS_ALLOWED_ORIGINS "http://localhost:${API_PORT},http://127.0.0.1:${API_PORT}"
fi
chmod 600 .env

# Configure Nginx & SSL Certificate
if [[ "$USE_NGINX" == "true" ]]; then
  install_nginx_if_needed

  if [[ "$ACCESS_MODE" == "1" ]]; then
    install_certbot_if_needed "false"
    info "写入临时 HTTP Nginx 配置用于 ACME HTTP-01 验证..."
    write_nginx_http_only "$DOMAIN" "$API_PORT" "$WEB_PORT"

    info "正在向 Let's Encrypt 申请域名证书：${DOMAIN} ..."
    certbot certonly --webroot -w /var/www/html \
      -d "$DOMAIN" \
      --email "$CERT_EMAIL" \
      --agree-tos --non-interactive --keep-until-expiring \
      --deploy-hook "systemctl reload nginx"

    CERT_FULLCHAIN="/etc/letsencrypt/live/${DOMAIN}/fullchain.pem"
    CERT_PRIVKEY="/etc/letsencrypt/live/${DOMAIN}/privkey.pem"
    write_nginx_https "$DOMAIN" "$CERT_FULLCHAIN" "$CERT_PRIVKEY" "$API_PORT" "$WEB_PORT"
    setup_cert_autorenew
    ok "HTTPS 证书申请与 Nginx 反向代理配置成功！"

  elif [[ "$ACCESS_MODE" == "2" ]]; then
    install_certbot_if_needed "true"
    mkdir -p /etc/letsencrypt
    CF_INI="/etc/letsencrypt/cloudflare-${DOMAIN}.ini"
    (
      umask 077
      echo "dns_cloudflare_api_token = ${CF_API_TOKEN}" > "$CF_INI"
    )
    chmod 600 "$CF_INI"

    info "正在通过 Cloudflare DNS API 申请 Let's Encrypt 证书：${DOMAIN}（约需 30 秒 DNS 传播）..."
    certbot certonly \
      --dns-cloudflare \
      --dns-cloudflare-credentials "$CF_INI" \
      --dns-cloudflare-propagation-seconds 30 \
      -d "$DOMAIN" \
      --email "$CERT_EMAIL" \
      --agree-tos --non-interactive --keep-until-expiring \
      --deploy-hook "systemctl reload nginx"

    CERT_FULLCHAIN="/etc/letsencrypt/live/${DOMAIN}/fullchain.pem"
    CERT_PRIVKEY="/etc/letsencrypt/live/${DOMAIN}/privkey.pem"
    write_nginx_https "$DOMAIN" "$CERT_FULLCHAIN" "$CERT_PRIVKEY" "$API_PORT" "$WEB_PORT"
    setup_cert_autorenew
    ok "Cloudflare DNS 证书申请与 Nginx 反向代理配置成功！"

  elif [[ "$ACCESS_MODE" == "3" ]]; then
    write_nginx_https "$DOMAIN" "$CERT_FULLCHAIN" "$CERT_PRIVKEY" "$API_PORT" "$WEB_PORT"
    ok "已使用自定义证书配置 Nginx HTTPS 反向代理！"

  else
    write_nginx_http_only "$DOMAIN" "$API_PORT" "$WEB_PORT"
    ok "已配置 Nginx HTTP 80 端口反向代理！"
  fi
fi

# ---------------------------------------------------------------------------
# Step 6: Storage Permissions, Docker Build & Launch
# ---------------------------------------------------------------------------
echo ""
echo -e "${BOLD}==================== 4/4 构建并启动 Aclex 全套服务 ====================${NC}"

mkdir -p storage/{tmp,videos,images,audio,recordings,covers,subtitles} backups
chmod 644 migrations/*.sql deploy/redis/redis.conf.template 2>/dev/null || true
chown -R 10001:10001 storage
ok "存储目录权限已初始化 (UID/GID 10001)。"

info "正在拉取预构建镜像并启动 Docker 容器（拉不到时自动本地构建，约需 3-6 分钟，请耐心等待）..."
bash "${ROOT_DIR}/scripts/pull-or-build.sh" refresh
docker compose up -d --wait postgres
info "正在校验并应用数据库迁移..."
for migration in "${ROOT_DIR}"/migrations/*.up.sql; do
  docker compose exec -T postgres \
    sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
    < "$migration" >/dev/null
done
docker compose up -d --remove-orphans

info "等待 API 与 Web 控制台就绪..."
READY="false"
for _ in $(seq 1 45); do
  if curl -fsS "http://127.0.0.1:${API_PORT}/api/v1/system/health" >/dev/null 2>&1 \
     && curl -fsSI "http://127.0.0.1:${API_PORT}/" >/dev/null 2>&1; then
    READY="true"
    break
  fi
  sleep 2
done

if [[ "$READY" == "true" ]]; then
  ok "Aclex 核心服务全部启动并健康运行！"
else
  warn "服务仍在初始化中，稍后可执行 'aclex status' 或 'aclex logs' 查看进度。"
fi

if [[ "$ENABLE_MONITORING" == "true" ]]; then
  info "正在启动可选监控套件 (Prometheus + Grafana)..."
  # --env-file is required: the compose file lives in deploy/compose, so
  # Compose would not find the project .env (Grafana password etc.) alone.
  docker compose --env-file "${ROOT_DIR}/.env" -f deploy/compose/monitoring.yaml up -d || warn "监控套件启动失败，可稍后手动启动：docker compose --env-file .env -f deploy/compose/monitoring.yaml up -d"
fi

# Register global CLI command (back up a pre-existing foreign command first)
chmod +x "${ROOT_DIR}/scripts/"*.sh "${ROOT_DIR}/setup.sh" "${ROOT_DIR}/install.sh" 2>/dev/null || true
if [[ ( -e /usr/local/bin/aclex || -L /usr/local/bin/aclex ) \
      && "$(readlink /usr/local/bin/aclex 2>/dev/null || true)" != "${ROOT_DIR}/scripts/aclex-cli.sh" ]]; then
  backup_foreign_file /usr/local/bin/aclex >/dev/null
fi
ln -sf "${ROOT_DIR}/scripts/aclex-cli.sh" /usr/local/bin/aclex
ok "已注册全局管理命令：aclex (/usr/local/bin/aclex)"

# Optional: auto-generate Apple Shortcuts API Key
GENERATED_API_KEY=""
if [[ "$CREATE_SHORTCUT_KEY" == "true" && "$READY" == "true" ]]; then
  info "正在自动创建用于苹果快捷指令的初始 API Key..."
  API_KEY_OUT="$(ACLEX_INSTALL_DIR="$ROOT_DIR" bash "${ROOT_DIR}/scripts/aclex-cli.sh" apikey "iOS-Shortcuts" 2>/dev/null || true)"
  GENERATED_API_KEY="$(echo "$API_KEY_OUT" | grep -oE 'mh_live_[A-Za-z0-9_-]+' | head -n 1 || true)"
fi

# ---------------------------------------------------------------------------
# Final Summary
# ---------------------------------------------------------------------------
if [[ "$USE_HTTPS" == "true" ]]; then
  ACCESS_URL="https://${DOMAIN}"
elif [[ "$USE_NGINX" == "true" && "$DOMAIN" != "_" ]]; then
  ACCESS_URL="http://${DOMAIN}"
elif [[ "$USE_NGINX" == "true" && -n "${PUBLIC_IPV4:-}" ]]; then
  # Nginx default server on port 80: reachable via the public IP, no port suffix
  ACCESS_URL="http://${PUBLIC_IPV4}"
else
  # No Nginx: compose binds API/Web to 127.0.0.1 only, so a public-IP URL
  # would not answer. Report the address that actually works.
  ACCESS_URL="http://127.0.0.1:${API_PORT}"
fi

echo ""
echo -e "${BOLD}${GREEN}========================================================================${NC}"
if [[ "$READY" == "true" ]]; then
  echo -e "${BOLD}${GREEN}                  Aclex 部署完成！所有服务已就绪                     ${NC}"
else
  echo -e "${BOLD}${YELLOW}        Aclex 已安装，但服务健康检查未通过（未确认就绪）          ${NC}"
  echo -e "${YELLOW}        请执行 aclex status / aclex logs 查看原因，修复后再访问。${NC}"
fi
echo -e "${BOLD}${GREEN}========================================================================${NC}"
echo -e "  Web 管理后台   : ${BOLD}${CYAN}${ACCESS_URL}${NC}"
echo -e "  健康检查接口   : ${ACCESS_URL}/api/v1/system/health"
echo -e "  管理员用户名   : ${BOLD}${ADMIN_USERNAME}${NC}"
echo -e "  管理员邮箱     : ${ADMIN_EMAIL}"
echo -e "  管理员密码     : ${BOLD}${YELLOW}${ADMIN_PASSWORD}${NC}"
if [[ "$APP_ENV_TO_SET" == "development" ]]; then
  echo -e "  运行模式       : ${YELLOW}development（管理员密码不足 12 位，已跳过 production 弱密码检查；改强密码后可切回 production）${NC}"
fi
echo -e "------------------------------------------------------------------------"
echo -e "${BOLD}  📱 苹果快捷指令（Apple Shortcuts）核心参数：${NC}"
echo -e "  解析接口 URL   : ${BOLD}${CYAN}${ACCESS_URL}/api/v1/parser/auto${NC}"
echo -e "  请求方法       : POST (JSON)"
echo -e "  请求头         : X-API-Key: ${BOLD}${GREEN}${GENERATED_API_KEY:-<请在后台「系统设置 -> API 密钥管理」创建>}${NC}"
echo -e "  请求体字段     : url = <分享链接或文案>, media_kind = auto, live_photo_mode = video|motion|livp|mov|image|both"
echo -e "------------------------------------------------------------------------"
echo -e "${BOLD}  🛠️  常用全局管理命令：${NC}"
echo -e "  aclex status   查看容器状态与健康检查"
echo -e "  aclex stats    实时查看容器 CPU / 内存占用"
echo -e "  aclex doctor   一键环境自检（容器/权限/磁盘/Nginx/OpenList）"
echo -e "  aclex info     查看服务地址与账号信息"
echo -e "  aclex version  查看程序版本与镜像标签"
echo -e "  aclex logs     查看实时运行日志"
echo -e "  aclex apikey   随时新建一个 API Key"
echo -e "  aclex update   一键拉取最新代码并重建更新"
echo -e "  aclex backup   备份数据库与配置（aclex restore 恢复）"
echo -e "  aclex openlist 将 OpenList 容器一键接入 Aclex 内网"
echo -e "  aclex clean    安全清理悬空 Docker 镜像"
echo -e "  aclex cert     检查并续期 SSL 证书"
echo -e "${BOLD}${GREEN}========================================================================${NC}"
echo -e "${YELLOW}安全提示：以上密码与 API Key 仅在此显示一次，请妥善保存！${NC}"
if [[ "$USE_HTTPS" == "true" ]]; then
  echo -e "${CYAN}防火墙提示：请确保云服务器安全组已放行 TCP 80 与 TCP 443 端口。${NC}"
fi
if [[ "$USE_NGINX" != "true" ]]; then
  echo -e "${YELLOW}访问说明：未启用 Nginx，Web/API 端口只监听 127.0.0.1，公网 IP 加端口打不开（这是有意的安全默认）。${NC}"
  echo -e "  本机访问：${ACCESS_URL}；远程访问请用 SSH 隧道（ssh -L ${API_PORT}:127.0.0.1:${API_PORT} 服务器），"
  echo -e "  或自行用 Caddy/Nginx/Cloudflare Tunnel 反代 127.0.0.1:${API_PORT}，"
  echo -e "  或重新运行 aclex install 选择域名模式。"
fi

# Do not claim success (or exit 0) when health checks never passed.
if [[ "$READY" != "true" ]]; then
  err "服务未确认就绪，安装以失败状态退出。排查：aclex status / aclex logs"
  exit 1
fi
