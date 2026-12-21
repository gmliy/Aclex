# Aclex 系统架构文档

## 架构模式

采用 **模块化单体（Go Core API） + 独立异步 Worker** 架构，兼顾个人自托管部署的简洁性与清晰的服务安全边界。

## 服务职责拆分

Compose 默认运行 **7 个精简容器服务**（以及可选的 Prometheus + Grafana 监控套件）：

| 服务 | 技术栈 | 核心职责 |
| :--- | :--- | :--- |
| `web` | TypeScript / Next.js 16 | 管理后台（导航 11 页 + 登录/图片解析页），通过同源 `/api/` REST 接口与 SSE 实时交互，仪表盘每 3 秒实时刷新容器资源监控 |
| `api` | Go 1.26 | 核心 REST API (`/api/v1/`)、JWT/API Key/签名票据鉴权、SSRF 拦截、AES-256-GCM 凭据加密、零落盘媒体代理下载、Cloudflare R2 / S3（SigV4 单片/分片）与 OpenList 上传、SSE 推送；**内嵌 `scheduler` 调度协程**（直播间定时开播轮询、自动触发录制、僵死任务恢复，可通过 `EMBED_SCHEDULER` 开关） |
| `recorder` | Go 1.26 + FFmpeg | 独立直播录制容器（重启 `api`/`parser` 不中断正在进行的录播），负责并发控制、分段录制、断流自动重连与离线二次复检 |
| `parser` | Python 3.11 + FastAPI + FFmpeg | 15+ 平台适配器（视频/图集/15 个直播平台 + 通用站点）、`yt-dlp` / `gallery-dl` / 原生解析引擎、Cookie 健康检查、iOS `.livp`/`.mov` 与安卓 Motion Photo 封装、DASH/HLS 实时混流；**内嵌 `media-worker` 守护进程**（`ffprobe` 校验、录播 `.ts` 分段无损合并 `.mp4`、封面生成并晋升入库，可通过 `EMBED_MEDIA_WORKER` 开关） |
| `postgres` | PostgreSQL 15 | 业务数据、用户与配额、API Key、加密凭据、直播间/录制/媒体元数据 |
| `redis` | Redis 7 | 任务队列、录制控制信号、Pub/Sub SSE 事件总线 |
| `docker-socket-proxy` | Docker Socket Proxy 3.4 | 只读转发 Docker API（仅 `CONTAINERS` + `PING`，禁用 `POST`），供仪表盘实时展示容器 CPU/内存；API 容器不直接挂载 `docker.sock` |

> 说明：
> - 仓库中保留了独立的 `apps/scheduler` 与 `services/media-worker` 入口源码（以及早期 `services/downloader`）以兼容单元测试或独立扩展场景；默认 Compose 栈将其内嵌至 `api` 与 `parser`，将容器数从 9 个精简至 7 个且不改变原有数据卷与 `.env` 结构。
> - 可选监控套件（Prometheus + Grafana）定义在 `deploy/compose/monitoring.yaml`，可通过 `docker compose --env-file .env -f deploy/compose/monitoring.yaml up -d` 启动，端口仅绑定 `127.0.0.1`。

## 存储后端与同步流

Aclex 支持 4 种存储后端，均可在后台「系统设置」中配置并一键测试连接：

1. **本地存储 (`local`)**：文件保存在挂载目录 `./storage`（容器内 `/data/storage`）。
2. **Cloudflare R2 (`r2`)**：内置零依赖 AWS SigV4 客户端（`apps/api/pkg/s3client`），自动区分单片上传（≤32 MiB）与分片上传（16 MiB 分片），支持目录前缀、公开访问域名与 1 小时预签名直链播放/下载。
3. **S3 兼容对象存储 (`s3`)**：支持 AWS S3（自动虚拟主机风格与区域域名）、阿里云 OSS、腾讯云 COS、MinIO 等。
4. **OpenList 网盘 (`openlist`)**：通过独立部署的 OpenList 服务上传至 115、夸克、Google Drive 等挂载网盘，支持在线目录浏览与自动上传。

配合「上传后清理本地副本（`storage_delete_local`）」开关，可实现「录制先落盘合并 → 自动上传远程存储 → 删除本地释放磁盘 → 媒体库在线播放/下载自动跳转预签名直链」的闭环。

## 安全设计

1. **双层 SSRF 防护**：Go API（`guardedDialContext` + DNS 绑定拨号）与 Python Parser（`validate_external_url` + 逐跳重定向复检）双层拦截内网网段、环回地址与云元数据地址（`169.254.169.254` 等）。
2. **最小权限环境隔离**：`compose.yaml` 不再向任何容器全量注入 `.env`，`parser`（含内嵌 `media-worker`）无法接触 `JWT_SECRET`、`CREDENTIAL_ENCRYPTION_KEY`、`ADMIN_PASSWORD` 或 `POSTGRES_PASSWORD`。
3. **凭据加密**：平台 Cookie、R2/S3 Secret Access Key 与 OpenList 密码均以 AES-256-GCM 加密后持久化，接口永不回显明文或密文。
4. **无 Shell 注入**：外部工具（`yt-dlp`、`gallery-dl`、`ffmpeg`、`ffprobe`）全部通过参数数组执行（Go `exec.CommandContext` / Python `subprocess(..., shell=False)`），并对本地文件分析强制 `-protocol_whitelist file,pipe`。
5. **路径穿越防护与防 XSS**：本地文件读写统一经由 `Storage.ResolvePath` 限制在 `STORAGE_ROOT` 内；不安全文件类型（HTML/SVG/JS/XML）强制以 `application/octet-stream` 附件下载，无论本地还是远程重定向均生效。
6. **日志脱敏**：记录 URL 与报错前自动脱敏密码及 `token`/`cookie`/`sig`/`sessdata` 等敏感字段。
