# 更新日志

## v0.4.1（2026-12-30）

### 新功能与体验优化

- **视频无损裁剪并自动入库**：
  - 媒体播放器新增「剪辑」无损裁剪面板，支持实时获取当前播放时间设为起点/终点、±1s 微调、自定义片段标题，以及通过 SSE + 轻量轮询实时展示裁剪进度与结果（完成后可一键切换播放新片段）。
  - 新增后端接口 `POST /api/v1/media/{id}/trim`、`GET /api/v1/media/trim-jobs/{job_id}/status` 与内部回调 `PATCH /api/v1/internal/trim-jobs/{job_id}`，自动校验存储配额、磁盘水位与时长范围。
  - `media-worker` 新增 FFmpeg 流拷贝无损裁剪（`trim_media_lossless`，原文件完全保留不动），自动校验完整性、抽取封面并入库至媒体库；录播剪辑片段在媒体库卡片中支持展示自定义片段标题。
- **播放器交互升级**：支持键盘快捷键（空格播放/暂停、`←`/`→` 快退快进 10s、`M` 静音、`F` 全屏、`[`/`]` 切换上一条/下一条），媒体库播放器支持直接上下切换条目，移除重复倍速栏，统一使用原生播放器倍速控制。

## v0.4.0（2026-12-28）

### 架构精简（5 容器 + 1 统一多架构镜像）

- **7 容器 → 5 默认容器**：前端切换为 Next.js 静态导出（`output: "export"`），由 Go `aclex-api` 直接托管在 `:8080`（带 `/_next/static` 长期不可变缓存、HTML `no-store` 与安全响应头），彻底移除独立 Node.js `web` 容器；`docker-socket-proxy` 移入可选 `profiles: ["docker-stats"]`。
- **4 构建包 → 1 统一多架构包（`ghcr.io/gmliy/aclex`）**：新增根目录多阶段 `Dockerfile`（移除未使用的 Debian `nodejs`，内置 `fonts-dejavu-core` 与 `tzdata`），`api` / `parser` / `recorder` 共享单一 `amd64` + `arm64` 镜像；移除废弃的 `apps/scheduler`、`services/downloader` 与旧分服务 Dockerfile，拉取流量与磁盘占用大幅降低。
- **版本号自动同步**：侧边栏自动同步 `/api/v1/system/health` 返回的后端真实版本，移除 `compose.yaml` 从 `.env` 覆盖 `APP_VERSION` 的配置，彻底避免升级后显示旧版本号。

### 新功能

- **多渠道通知与 Telegram 双向交互机器人**：
  - Telegram 支持 3 次失败退避重试与 429 `retry_after`、录制/转存完成附带封面图推送、勿扰时段（系统/安全告警自动穿透）。
  - 新增 **Bark（iOS/macOS）** 推送与一键测试；新增 **飞书 / 企业微信 / 钉钉 / Discord / ntfy** 格式化 Webhook 与测试接口。
  - 新增可选 **Telegram 双向交互机器人**（严格校验已配置的 `chat_id`），支持 `/help`、`/status`、`/live`、`/daily`、`/rec`、`/stop`、`/addroom`、`/parse` 及直接发送链接自动解析保存。
- **AI 视觉挑图全面升级**：新增 7 组主流视觉模型预设（MiniCPM-V 4.7、NVIDIA Nemotron/Qwen/GLM-5.3、Gemini 3.5 Flash/Lite），按模型家族精准控制思考模式（含 Gemini `reasoning_effort: "none"`），新增备用视觉模型自动故障转移、安全拒答首批短路、多批次封面决胜轮，以及媒体库一键「AI 重挑封面/截图」（`POST /api/v1/media/{id}/re-curate-snapshots`）。
- **直播录制与归档增强**：
  - 新增 **虎牙（huya）** 原生直播适配与抗校验流地址解析（共 16 平台）；
  - 失败/中断录播支持保留分片一键「重新合并」（`POST /api/v1/recordings/{id}/retry-merge`）；
  - 直播间编辑弹窗新增单房间**定时监控窗口（`schedule_start`/`schedule_end`）**、**独立归档目录（`target_dir`）**与**跳过 AI 挑图（`skip_ai_snapshot`）**；
  - 新增 `{platform}/{streamer}` 归档子目录模板（OpenList 自动递归建目录）、已同步本地文件 N 天自动清理及快手 Cookie 池实时状态面板。
- **解析与快捷指令增强**：支持视频一键提取 `.m4a`/`.mp3` 音频、重复链接提醒；`POST /api/v1/parser/auto` 新增 `media_kind: "audio"` 与 `save_only: true`，新增 `POST /api/v1/shortcuts/add-room` 分享直播间一键加监控。

### 修复与安全加固

- 修复调度器 `recoverStuckTasks` 的 PostgreSQL `text * interval` 语法报错（改用 `make_interval`）并记录恢复错误日志；补齐 `ended_at IS NULL` 活跃录制过滤；新增 `live_monitor_tasks` 3 天分批自动清理与索引。
- 修复 `recorder` 无加密密钥导致开录/失败/Cookie 失效通知静默失败的问题，改为经内部令牌接口委派 `api` 统一发送。
- 修复安全告警客户端 IP 获取绕过 `TrustedProxyCIDRs`、部分保存设置重置分段时长、总览统计时区以及全新安装迁移文件权限（统一 `chmod 644`）问题；补齐 `api` 容器 `FFMPEG_MERGE_TIMEOUT_SECONDS`。

## v0.3.0（2026-12-27）

### 新功能

- **FFmpeg 原生无缝分段保存**：在「系统设置 → 录制与并发」新增 `recording_split_minutes`（如设为 `120` 分钟，同时把「单次总录制上限」保持为 `0`），录制器使用 FFmpeg 原生 `-f segment` 与 `-segment_list` 持续拉流不断开，满时长自动将已封口分段原子移交 `media-worker` 异步转封装 MP4、抽高清截图并触发云端上传，实现 0 断流、0 漏录、0 次额外平台开播请求。
- **直播录制自动高清多图截图与按主播聚合相册**：每次录制合并完成后自动采样并基于亮度/对比度/色彩饱和度与 dHash + MAD 相似度去重精选高清截图（默认 6 张，可自由配置张数，最高分帧同步升级为录播封面）；媒体库「图片」分类支持按「平台 + 主播」2×2 相册聚合、高清大图预览、批量多选与整组删除，录播卡片新增快捷「查看截图」入口。
- **AI 视觉大模型智能挑图**：在「系统设置 → 录制与并发」新增可选的 AI 视觉挑图配置（支持任意 OpenAI 兼容接口，默认预填 NVIDIA Nemotron 3.5 Super VL，内置 Google Gemini 一键预设与自定义挑图偏好提示词），采用 3 倍候选池与分批 420px 4×4 高清网格挑图，支持一键视觉连通测试，异常时自动无感降级为本地去重挑图。
- **录制中跳过开播检测与停录冷却**：新增内部接口 `GET /api/v1/internal/live-rooms/{id}/recording-active`，`parser` 周期巡检前二次核对是否处于录制中，录制中自动跳过开播检测（手动检测仍强制执行）；停录或下播时同步顺延 `next_check_at`，降低平台风控消耗。

### 修复

- 修复无缝分段保存时间兜底阈值过早触发（120 分钟提前 15 秒切段导致仅保存 90 分钟）的问题，正常连续录制等待最后一片完整封口后输出完整时长成片。
- 放宽 `idx_recording_sessions_one_active_per_room` 唯一索引至仅约束采集/排队中会话（`ended_at IS NULL`），后台合并与主录制并发槽互不阻塞。
- 修复移动端输入框聚焦自动放大与布局错位问题；修复 SSE 后台刷新误清空相册多选状态与确认弹窗层级问题；精简媒体库更多菜单中的冗余「下载封面」项。
- 升级 `go-redis/v9`、`FastAPI` / `Starlette` / `Uvicorn`、`Next.js` / `lucide-react` 等依赖。

## v0.2.0（2026-12-25）

### 新功能

- **快手多 Cookie 池**：同一平台可保存多个带名称的 Cookie（最多 8 个），直播检查时轮询使用，单个账号被限流自动冷却并切换下一个；平台页可查看、删除已保存账号，健康检查会逐个验证并报告有效/失效数量。Cookie 弹窗的「凭据名称」输入框在手机上改为整行显示，不再被提示文字挤没。
- **仅解析 API Key + 保存位置绑定**：创建密钥时可选 `parse` 仅解析权限（只能解析和下载本次结果，看不到媒体库、删不了东西，适合填进苹果快捷指令），并绑定保存位置（本机 / OpenList 指定目录 / R2 / S3 / 仅手机）；`rate_limit_per_min` 传 `0` 表示不限次，适合多人共用。`aclex apikey [name] [save_to] [save_dir]` 命令同步支持。
- **快捷指令直链优先**：`POST /api/v1/parser/auto` 新增 `preferred_download_urls` / `fallback_download_urls` / `download_mode` / `download_headers`，抖音/快手/皮皮虾/微博优先走平台直链不占服务器流量，失败回退服务器中转；旧字段 `download_urls` 保持不变，旧版快捷指令不用改。
- **录制状态更清楚**：停止录制时区分「停止中」与「合并保存中」两个阶段；已有房间可直接修改检查间隔，不用删了重建。
- **录制盘可独立挂载**：新增 `RECORDINGS_DIR` 环境变量，录制文件可放到单独的大容量磁盘，仪表盘双盘空间分别显示。

### 修复

- 录制合并失败时保留分段文件，不再把失败的录制标成已完成导致文件丢失。
- 快手房间不存在与主播离线分开判定，手动检查不再被去重挡掉；Cookie 检查遇到临时超时/5xx 不再误报失效。
- 小红书 `xhslink.com` 短链解析修复，且不再把用户 Cookie 带到跳转域名。
- 抖音直播检查在 TLS 握手卡住时自动换通道重试。
- 平台管理页隐藏「通用解析」条目（它本来就没有可开关的配置，解析回退逻辑不变）。
- 录制器、媒体后处理与解析服务的若干稳定性修复（HLS 持久连接崩溃、上传状态重试、请求截止时间等）。

## v0.1.0（2026-12-21）

Aclex 首个公开版本。

### 核心功能

- **媒体解析与一键存存储**：支持抖音、快手、Bilibili、微博、小红书、皮皮虾、YouTube、TikTok、X、Twitch、Instagram、Pinterest、Pixiv 及通用站点；B 站/YouTube 高清 DASH 实时混流、Twitch HLS 转 MP4、图集流式 ZIP 打包；解析结果自动展示真实用户头像与作者用户名，支持零落盘直下或一键直存服务器 / OpenList / Cloudflare R2 / S3。
- **全平台实况图**：抖音、快手、微博、小红书实况图解析，输出 iOS 动态视频 / `.livp` / `.mov`（可合成原生 LIVE 角标）及安卓原生动态照片（Google Motion Photo XMP）。
- **15 平台直播自动录制**：抖音、Bilibili、快手、YY 直播、斗鱼、网易 CC、龙珠、SOOP、PandaTV、映客、花椒、六间房、九秀、Twitch、YouTube；自动分段录制、断流重连、离线复检、1 秒级停止响应、无损合并 MP4 与封面生成。
- **多存储后端与自动同步**：本地存储、Cloudflare R2、S3 兼容对象存储（AWS S3 / OSS / COS / MinIO）、OpenList 网盘（115 / 夸克 / Google Drive）；上传中取消、失败一键重试、预签名直链播放。
- **Telegram Bot 通知中心**：9 项独立开关，Bot Token AES-256-GCM 加密存储，任务失败告警、转存完成推送、Cookie 失效巡检、磁盘告警与每日汇总。
- **极简自适应后台与安全加固**：中英双语、深/浅/跟随系统主题、SSE 实时更新与容器监控；双层 SSRF 防护、AES-256-GCM 凭据加密、非 root 容器与 Docker Socket Proxy 隔离。

### 部署与运维

- Docker Compose 一键部署，GHCR 提供 `amd64` / `arm64` 双架构预构建镜像（`ghcr.io/gmliy/aclex-api` / `aclex-web` / `aclex-parser` / `aclex-recorder`）。
- 交互式安装向导 `setup.sh`：自动安装依赖、配置 Nginx 与 HTTPS、生成安全密钥、注册全局 `aclex` 命令。
- 运维命令：`aclex status / stats / doctor / info / version / logs / update / apikey / backup / restore / openlist`。

### 文档

- 项目 Wiki：安装部署、存储配置、快捷指令与 API、平台支持、直播录制、运维排障。
- 开发者文档：`docs/ARCHITECTURE.md`、`docs/API.md`、`docs/DEVELOPMENT.md`、`packages/contracts/openapi.yaml`。
