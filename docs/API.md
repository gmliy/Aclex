# Aclex REST API 文档

统一前缀：`/api/v1/`  
OpenAPI 契约文件：[packages/contracts/openapi.yaml](../packages/contracts/openapi.yaml)

## 统一响应格式

```json
{
  "code": "OK",
  "message": "success",
  "data": {},
  "meta": { "page": 1, "page_size": 20, "total": 100, "total_pages": 5 }
}
```

## 认证方式

- `Authorization: Bearer <jwt_token>`（通过 `POST /api/v1/auth/login` 获取）
- `X-API-Key: aclex_live_...`（通过 `POST /api/v1/auth/api-keys` 或 `aclex apikey` 生成）
- 媒体流/下载/SSE 签名票据：`?token=<ticket>`（通过 `POST /api/v1/auth/stream-token` 签发，或由 `POST /api/v1/parser/auto` 自动附加到 `download_urls` / `zip_url`）
- API Key 权限（`scopes`）：`parse` 仅解析（只能调用 `POST /api/v1/parser/auto` 并下载该次结果，适合苹果快捷指令）、`read` 只读、`write` 写入、`admin` 管理员。创建时可绑定保存位置 `save_to`（空=跟随后台自动保存位置，`none`=仅手机，`local`/`openlist`/`r2`/`s3`/`default`）与目录 `save_dir`；绑定后解析请求里的 `save_to`/`target_dir` 不再生效，仅解析密钥也不能在请求里自选保存位置。`rate_limit_per_min` 显式传 `0` 表示不限次（多人共用一把密钥时用），不传默认 60/min。
- 默认无未认证回退：未带有效凭据的请求一律返回 `401`。仅显式设置 `ALLOW_UNAUTHENTICATED_ADMIN=true` 时才回退到初始管理员（仅适用于可信内网）。

## 核心接口列表

| 模块 | 方法与路径 | 说明 |
| :--- | :--- | :--- |
| 认证 | `POST /api/v1/auth/login` | 账号密码登录，签发 JWT（含频率限制） |
| 认证 | `GET /api/v1/auth/me` | 获取当前用户信息与每日解析/存储配额 |
| 认证 | `POST /api/v1/auth/change-password` | 修改当前账号密码 |
| 认证 | `POST /api/v1/auth/stream-token` | 签发短期媒体/SSE 签名票据（`purpose`: `media` / `sse`） |
| API Key | `GET/POST /api/v1/auth/api-keys`, `DELETE /api/v1/auth/api-keys/{id}` | API Key 列表、创建（支持 `scopes` / `save_to` / `save_dir` / `rate_limit_per_min`）与吊销 |
| 设置 | `GET/PUT /api/v1/auth/settings` | 录制分段、并发上限、存储后端（`local`/`r2`/`s3`/`openlist`）、`storage_delete_local`、R2/S3/OpenList 配置与 Webhook |
| 平台 | `GET /api/v1/platforms`, `PATCH /api/v1/platforms/{code}` | 平台列表（含 `cookie_required` 标识）与启停控制 |
| 平台 | `POST /api/v1/platforms/{code}/credentials` | AES-256-GCM 加密保存平台 Cookie |
| 平台 | `POST /api/v1/platforms/{code}/health-check` | 平台适配器与 Cookie 登录态健康检查 |
| 同步解析（快捷指令） | `POST /api/v1/parser/auto` | 同步解析视频/图集/实况图；支持 `url`、`media_kind`、`live_photo_mode`（`video`/`motion`/`mov`/`livp`/`both`/`image`），返回带签名票据的 `download_urls`、`motion_photo_urls`、`items[]`、`zip_url`，以及直链优先的 `preferred_download_urls` / `fallback_download_urls` / `download_mode`（`direct`/`mixed`/`proxy`）/ `download_headers` |
| 异步解析 | `POST /api/v1/parser/video`, `POST /api/v1/images/parse` | 单条/批量异步解析（支持 `media_kind: auto|video|image`） |
| 解析任务与代理下载 | `GET/DELETE /api/v1/parser/tasks`, `GET /api/v1/parser/tasks/{id}`, `GET /api/v1/images/tasks` | 解析历史查询、详情与清空 |
| 代理流式下载 | `GET /api/v1/parser/tasks/{id}/media` | 零落盘代理预览/下载，支持 `download=1`、`index=N`、`part=video\|mov\|livp\|motion`、`all=1`、`live_mode=motion\|livp`、`kind=thumb`、`token=...`，以及 DASH/HLS 自动混流 |
| 直播间 | `GET/POST /api/v1/live/rooms`, `PATCH/DELETE /api/v1/live/rooms/{id}`, `POST /api/v1/live/rooms/{id}/check` | 直播间增删改查、手动立即检测开播状态 |
| 直播录制 | `GET/POST/DELETE /api/v1/recordings`, `POST /api/v1/recordings/{id}/stop`, `DELETE /api/v1/recordings/{id}` | 录制列表（`status` 支持逗号多选）、启动/停止/删除录制、清空已完成记录 |
| 媒体库 | `GET /api/v1/media`, `GET /api/v1/media/{id}/{stream\|download\|cover}` | 媒体列表（按平台/关键词筛选）、在线播放、下载与封面；已同步到 R2/S3 且清理本地的文件自动 302 跳转预签名直链 |
| 媒体库管理 | `DELETE /api/v1/media/{id}`, `POST /api/v1/media/batch-delete` | 单个或批量删除媒体文件 |
| 远程存储与网盘 | `POST /api/v1/storage/test` | 测试存储连接（`provider`: `r2` / `s3` / `openlist`；R2/S3 仅管理员） |
| 远程存储与网盘 | `POST /api/v1/media/{id}/upload-storage` | 后台上传媒体文件至 Cloudflare R2 或 S3（`provider`, `prefix`, `delete_local`） |
| 远程存储与网盘 | `GET /api/v1/openlist/dirs`, `POST /api/v1/media/{id}/upload-openlist` | 浏览 OpenList 目录、后台上传媒体文件至 OpenList 网盘 |
| 任务中心与 SSE | `GET/DELETE /api/v1/tasks`, `GET /api/v1/tasks/stream` | 统一任务列表（录制 + 远程上传）与 SSE 实时事件推送 |
| 系统与日志 | `GET /api/v1/system/health`, `GET /api/v1/system/overview`, `GET /api/v1/system/containers`, `GET/DELETE /api/v1/system/logs`, `GET /api/v1/workers` | 健康检查、仪表盘统计、实时容器 CPU/内存采样（管理员）、系统日志与 Worker 心跳 |
| 指标 | `GET /metrics` | Prometheus 指标导出（仅内网或管理员鉴权访问） |

## 常用接口示例

### 1. 快捷指令 / 同步解析 (`POST /api/v1/parser/auto`)

```bash
curl -sS -X POST "https://你的域名/api/v1/parser/auto" \
  -H "Content-Type: application/json" \
  -H "X-API-Key: aclex_live_你的密钥" \
  -d '{
    "url": "https://v.douyin.com/xxxxxxxx/",
    "media_kind": "auto",
    "live_photo_mode": "motion"
  }'
```

下载时优先用 `preferred_download_urls[i]`（抖音/快手/皮皮虾/微博为平台直链，微博需带 `download_headers` 里的 `Referer`；其余平台为服务器中转地址），失败再用同下标的 `fallback_download_urls[i]` 重试。`download_urls` 保持中转地址不变，兼容旧版快捷指令。

### 2. 测试对象存储 / OpenList 连接 (`POST /api/v1/storage/test`)

```bash
curl -sS -X POST "https://你的域名/api/v1/storage/test" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <jwt_token>" \
  -d '{
    "provider": "r2",
    "endpoint": "https://<account_id>.r2.cloudflarestorage.com",
    "region": "auto",
    "bucket": "my-bucket",
    "access_key": "<access_key_id>",
    "secret_key": "<secret_access_key>"
  }'
```

### 3. 手动上传媒体到 R2 / S3 (`POST /api/v1/media/{id}/upload-storage`)

```bash
curl -sS -X POST "https://你的域名/api/v1/media/<media_id>/upload-storage" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <jwt_token>" \
  -d '{
    "provider": "r2",
    "prefix": "recordings/2026",
    "delete_local": true
  }'
```
