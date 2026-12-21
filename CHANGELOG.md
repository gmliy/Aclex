# 更新日志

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
