# 更新日志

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
