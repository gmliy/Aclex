<p align="center">
  <img src="apps/web/public/aclex-icon.svg" alt="Aclex" width="110">
</p>

<h1 align="center">Aclex</h1>

<p align="center">
  <a href="https://github.com/gmliy/Aclex/actions/workflows/ci.yml"><img src="https://github.com/gmliy/Aclex/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/gmliy/Aclex/releases"><img src="https://img.shields.io/github/v/release/gmliy/Aclex?color=blue" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/gmliy/Aclex?cacheSeconds=86400" alt="License"></a>
  <a href="#快速安装"><img src="https://img.shields.io/badge/Docker-Compose-2496ED" alt="Docker Compose"></a>
  <a href="https://github.com/gmliy/Aclex/wiki"><img src="https://img.shields.io/badge/Docs-Wiki-2ea44f" alt="Wiki"></a>
</p>

<p align="center">
  <strong>简体中文</strong> | <a href="README.en.md">English</a>
</p>

自托管的全平台媒体解析、零落盘代理下载与直播自动录制工具，基于 Docker Compose 一键部署。

> **完整文档已整理至 [Wiki](https://github.com/gmliy/Aclex/wiki)**：
> [安装与部署](https://github.com/gmliy/Aclex/wiki/安装与部署指南) ·
> [存储与 R2/S3/OpenList](https://github.com/gmliy/Aclex/wiki/存储与对象存储配置) ·
> [苹果快捷指令与 API](https://github.com/gmliy/Aclex/wiki/苹果快捷指令与API指南) ·
> [平台与 Cookie](https://github.com/gmliy/Aclex/wiki/平台支持与Cookie配置) ·
> [直播监控与录制](https://github.com/gmliy/Aclex/wiki/直播监控与录制指南) ·
> [运维与排障](https://github.com/gmliy/Aclex/wiki/运维命令与故障排查)

## 核心功能

- **16 平台直播自动录制** — 支持抖音、Bilibili（支持填 UID）、快手、**虎牙、YY 直播、斗鱼、网易 CC、龙珠、SOOP、PandaTV、映客、花椒、六间房、九秀**、Twitch、YouTube；自动分段录制、断流重连、离线复检、1 秒级停止响应、无损合并 MP4、失败录播一键重新合并、单房间定时监控窗口与 AI 视觉挑图（支持备用视觉模型与媒体库按需重挑）。
- **媒体解析、音频提取与一键存存储** — 支持抖音、快手、Bilibili、**微博、小红书、皮皮虾**、YouTube、TikTok、X、Twitch、Instagram、Pinterest、Pixiv 及通用站点；支持 B 站/YouTube 高清 DASH 实时混流、**一键提取 `.m4a`/`.mp3` 音频**、重复链接提醒与图集流式 ZIP 打包；解析结果与媒体库自动展示**真实用户头像**与作者用户名（支持一键跳转平台主页），保存/下载文件自动命名为 **`平台_用户名_年月日_时分`**，支持零落盘直下或一键直存服务器 / OpenList 网盘 / Cloudflare R2 / S3。
- **多存储后端与自动归档** — 支持 **本地存储**、**Cloudflare R2**、**S3 兼容对象存储**（AWS S3 / OSS / COS / MinIO）与 **OpenList 网盘**（115 / 夸克 / Google Drive）；支持 **`{platform}/{streamer}` 自动归档子目录**（OpenList 自动递归建目录）、单房间独立归档目录、已同步本地文件 N 天自动清理、上传进度追踪、取消与一键重试。
- **多渠道通知与 Telegram 双向交互机器人** — 支持 **Telegram**（带封面图推送 + 3 次重试 + 可选双向指令 `/status` `/live` `/daily` `/rec` `/stop` `/addroom` `/parse` 与发链接自动解析）、**Bark（iOS/macOS）**、**飞书 / 企业微信 / 钉钉 / Discord / ntfy** 格式化 Webhook 与勿扰时段。
- **小白零代码快捷指令** — `POST /api/v1/parser/auto` 支持直链优先、`media_kind: "audio"` 音频提取与 `save_only: true` 静默云存；新增 `POST /api/v1/shortcuts/add-room` 分享直播间一键添加监控。
- **5 容器 + 1 统一镜像极致精简** — Go `api` 直接托管 Next.js 静态控制台（移除独立 Node.js `web` 容器），`api` / `parser` / `recorder` 共享单一多架构 GHCR 镜像 `ghcr.io/gmliy/aclex`（`amd64` + `arm64`），默认仅需 5 个容器（`postgres`、`redis`、`api`、`parser`、`recorder`），内置双层 SSRF 防护、AES-256-GCM 凭据加密与非 root 容器隔离。

## 界面预览

<details>
<summary>展开查看界面截图（PC 端 + 手机端，共 8 张）</summary>

| 页面 | PC 端 | 手机端 |
| :--- | :---: | :---: |
| 登录页 | ![登录页 PC](docs/screenshots/pc/login.png) | <img src="docs/screenshots/mobile/login.png" alt="登录页 手机端" width="220" /> |
| 仪表盘 | ![仪表盘 PC](docs/screenshots/pc/dashboard.png) | <img src="docs/screenshots/mobile/dashboard.png" alt="仪表盘 手机端" width="220" /> |
| 直播监控 | ![直播监控 PC](docs/screenshots/pc/live-monitor.png) | <img src="docs/screenshots/mobile/live-monitor.png" alt="直播监控 手机端" width="220" /> |
| 媒体库 | ![媒体库 PC](docs/screenshots/pc/media.png) | <img src="docs/screenshots/mobile/media.png" alt="媒体库 手机端" width="220" /> |

> 截图由 `Screenshots` 工作流在云端临时环境（全新空库 + 随机 dummy 凭据）自动生成，仅展示零数据干净界面。

</details>

## 快速安装

一键安装脚本推荐 **Ubuntu 22.04 / 24.04、Debian 12**；程序基于 Docker Compose（提供 `amd64` / `arm64` GHCR 预构建镜像），也支持其他 Linux 发行版、1Panel / 宝塔面板及群晖 / 飞牛 / Unraid 等 NAS 部署（最低 2 vCPU / 2 GB 内存，推荐 4 GB）：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/gmliy/Aclex/main/setup.sh)
```

向导会自动安装依赖、配置 Nginx 与 HTTPS 证书（支持 HTTP-01 / Cloudflare DNS-01 / 已有证书 / 前置反代 4 种模式）、生成安全密钥、拉取镜像并注册全局 `aclex` 命令。

常用管理命令：

```bash
aclex status    # 查看容器状态与健康检查
aclex stats     # 实时查看容器 CPU / 内存占用
aclex doctor    # 一键环境自检（容器/权限/磁盘/Nginx/OpenList）
aclex info      # 查看控制台、快捷指令地址与账号信息
aclex version   # 查看运行中版本与镜像标签
aclex update    # 自动备份数据库并滚动更新到最新版本
aclex apikey    # 快速创建一个新的快捷指令 API Key
aclex logs      # 查看实时日志（可指定服务名，如 aclex logs parser）
aclex backup    # 备份数据库与配置到 backups/（aclex restore 恢复）
aclex openlist  # 一键将 OpenList 容器接入 Aclex 内网
```

> 详细部署参数、`.env` 环境变量、固定版本与监控套件配置请见 Wiki：**[安装与部署指南](https://github.com/gmliy/Aclex/wiki/安装与部署指南)**、**[运维命令与故障排查](https://github.com/gmliy/Aclex/wiki/运维命令与故障排查)**。

## 快捷指令 5 步上手

获取 API Key（`aclex apikey iPhone` 或在后台「系统设置 → API 密钥管理」创建「仅解析」类型，可同时绑定保存位置如 OpenList 指定目录；仅解析密钥看不到媒体库、删不了东西，适合填进快捷指令），在 iPhone「快捷指令」开启 **在共享表单中显示**（只勾 URL 和文本，无输入时选获取剪贴板），添加 5 个动作即可：

1. **获取 URL 内容**：URL 填 `https://你的域名/api/v1/parser/auto`，方法选 **`POST`**，标头加 `X-API-Key` = `aclex_live_你的密钥`，JSON 请求体填 `url` = **快捷指令输入**、`media_kind` = `auto`、`live_photo_mode` = `video`。
2. **获取词典值**：键直接填 `data.preferred_download_urls`（直链优先：抖音/快手/皮皮虾/微博直接从平台 CDN 下载不占服务器流量，其余自动中转；旧版用的 `data.download_urls` 仍可用）。
3. **重复每一项**：对象自动连第 2 步。
4. **获取 URL 内容**（循环内）：URL 选 **重复项目**（默认 GET；微博直链需在标头加 `Referer: https://weibo.com/`，其他平台带上也无害）。直链失败自动回退中转的改法见 Wiki「方案 E」。
5. **存储到相簿**（循环内）：存入「最近项目」。

> 完整返回字段字典（含直链优先与回退字段）、**标题 / 作者 / 数量 / 分辨率 / 文件大小**完整通知搭建、**iOS 原生 LIVE 实况角标（Actions）**、**安卓动态照片**与 **ZIP 归档**教程请见 Wiki：**[苹果快捷指令与 API 指南](https://github.com/gmliy/Aclex/wiki/苹果快捷指令与API指南)**。

## 架构与文档

默认运行 **7 个精简容器**：`web`（Next.js 16）、`api`（Go 1.26，内嵌调度器 `scheduler`）、`parser`（Python 3.11 + FastAPI，内嵌媒体后处理 `media-worker`）、`recorder`（独立 Go + FFmpeg 直播录制，重启 API 不中断录播）、`postgres`（15）、`redis`（7）、`docker-socket-proxy`（只读代理）。

- Wiki 完整文档：[首页](https://github.com/gmliy/Aclex/wiki) · [存储配置](https://github.com/gmliy/Aclex/wiki/存储与对象存储配置) · [平台与 Cookie](https://github.com/gmliy/Aclex/wiki/平台支持与Cookie配置) · [直播录制](https://github.com/gmliy/Aclex/wiki/直播监控与录制指南)
- 开发者文档：[系统架构](docs/ARCHITECTURE.md) · [REST API](docs/API.md) · [OpenAPI 契约](packages/contracts/openapi.yaml) · [本地开发](docs/DEVELOPMENT.md) · [更新日志](CHANGELOG.md)

## 安全与致谢

本项目不提供 DRM 破解或付费墙绕过，请仅解析、下载、录制你有权访问的内容并遵守当地法律法规与平台条款。

基于 [yt-dlp](https://github.com/yt-dlp/yt-dlp)、[gallery-dl](https://github.com/mikf/gallery-dl)、[FFmpeg](https://ffmpeg.org)、[Deno](https://github.com/denoland/deno)、[Next.js](https://github.com/vercel/next.js) 等开源组件构建，第三方许可证见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
