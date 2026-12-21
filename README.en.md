<p align="center">
  <img src="apps/web/public/aclex-icon.svg" alt="Aclex" width="110">
</p>

<h1 align="center">Aclex</h1>

<p align="center">
  <a href="https://github.com/gmliy/Aclex/actions/workflows/ci.yml"><img src="https://github.com/gmliy/Aclex/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/gmliy/Aclex/releases"><img src="https://img.shields.io/github/v/release/gmliy/Aclex" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/gmliy/Aclex?cacheSeconds=86400" alt="License"></a>
  <a href="#quick-install"><img src="https://img.shields.io/badge/Docker-Compose-2496ED" alt="Docker Compose"></a>
  <a href="https://github.com/gmliy/Aclex/wiki"><img src="https://img.shields.io/badge/Docs-Wiki-2ea44f" alt="Wiki"></a>
</p>

<p align="center">
  <a href="README.md">简体中文</a> | <strong>English</strong>
</p>

A self-hosted media parser, zero-disk streaming proxy, and automated live-stream recorder deployed via Docker Compose.

> **Full documentation is available on the [Wiki](https://github.com/gmliy/Aclex/wiki)** (Chinese):
> [Installation](https://github.com/gmliy/Aclex/wiki/安装与部署指南) ·
> [Storage & R2/S3/OpenList](https://github.com/gmliy/Aclex/wiki/存储与对象存储配置) ·
> [Apple Shortcuts & API](https://github.com/gmliy/Aclex/wiki/苹果快捷指令与API指南) ·
> [Platforms & Cookies](https://github.com/gmliy/Aclex/wiki/平台支持与Cookie配置) ·
> [Live Recording](https://github.com/gmliy/Aclex/wiki/直播监控与录制指南) ·
> [CLI & Troubleshooting](https://github.com/gmliy/Aclex/wiki/运维命令与故障排查)

## Features

- **Zero-disk media parsing** — Supports Douyin, Kuaishou, Bilibili, YouTube, TikTok, X, Twitch, Instagram, Pinterest, Pixiv (native cookie-free AJAX), and generic sites; on-the-fly HD DASH remuxing, HLS VOD-to-MP4 remuxing, and streaming gallery ZIPs.
- **Cross-platform Live Photos** — Motion MP4, Apple `.livp` / `.mov` (for native LIVE badge via Actions), and Android Motion Photo `MVIMG_*.jpg` (Google Motion Photo XMP).
- **Automated live recording (15 platforms)** — Douyin, Bilibili (supports streamer UID), Kuaishou, YY Live, Douyu, NetEase CC, Longzhu, SOOP, PandaTV, Inke, Huajiao, 6.cn, Jiuxiu, Twitch, YouTube; segmented recording, reconnects, offline double-check, lossless MP4 merge, and covers.
- **Multi-backend storage** — **Local**, **Cloudflare R2**, **S3-compatible** (AWS S3 / OSS / COS / MinIO), and **OpenList** (115 / Quark / Google Drive), with connection tests, real cloud-drive progress tracking, **in-progress cancel, failed-upload one-click retry & dismiss**, optional local cleanup, and SigV4 presigned playback redirects.
- **Telegram Bot notifications (9 granular toggles)** — Encrypted Bot Token storage, optional forum topic Thread ID & custom API proxy, instant failure alerts (recording / merge / upload stages), transfer completion summaries, automated Cookie expiration monitoring, worker/recorder & low-disk alerts, scheduled daily digests, and optional start/complete/live/parse toggles.
- **Synchronous Shortcuts API** — `POST /api/v1/parser/auto` returns signed proxy URLs for one-tap saving from iOS / macOS Shortcuts.
- **Admin UI & security** — Bilingual (ZH/EN), dark mode, SSE live updates, **live real-time container CPU/memory monitor**; dual-layer SSRF protection, AES-256-GCM encrypted credentials, non-root containers, and read-only Docker Socket Proxy.

## Quick Install

The one-line installer is recommended on **Ubuntu 22.04 / 24.04 or Debian 12**; since Aclex runs via Docker Compose (`amd64` / `arm64` prebuilt GHCR images), it also works on other Linux distros, 1Panel / aaPanel, and NAS platforms (Synology / fnOS / Unraid). Minimum 2 vCPU / 2 GB RAM (4 GB recommended):

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/gmliy/Aclex/main/setup.sh)
```

The wizard installs dependencies, configures Nginx + HTTPS (HTTP-01, Cloudflare DNS-01, existing cert, or reverse-proxy mode), generates secrets, pulls images, and registers the global `aclex` CLI:

```bash
aclex status    # container status and health checks
aclex stats     # live container CPU / memory usage
aclex doctor    # full self-check (containers, perms, disk, Nginx, OpenList)
aclex info      # console URL, Shortcuts endpoint, admin info
aclex version   # running API version and image tag
aclex update    # backup DB and roll out latest release
aclex apikey    # create a new API key for Shortcuts
aclex logs      # tail logs (optionally specify a service)
aclex backup    # back up PostgreSQL DB and config (aclex restore to recover)
aclex openlist  # attach OpenList container to aclex_default network
```

## 5-Step Apple Shortcuts Quick Start

Create an API key (`aclex apikey iPhone` or Settings → API Keys), enable **Show in Share Sheet** (URLs + Text, fallback to Clipboard), and add 5 actions:

1. **Get Contents of URL**: `https://your-domain/api/v1/parser/auto`, Method **`POST`**, header `X-API-Key` = `aclex_live_your-key`, JSON body `url` = **Shortcut Input**, `media_kind` = `auto`, `live_photo_mode` = `video`.
2. **Get Dictionary Value**: key `data.download_urls`.
3. **Repeat with Each**: auto-linked to step 2.
4. **Get Contents of URL** *(inside repeat)*: URL = **Repeat Item** (default GET; signed ticket included).
5. **Save to Photo Album** *(inside repeat)*: save to Recents.

For the full 29-field dictionary, rich notifications (title, author, count, resolution, file size), native iOS LIVE badge (Actions), Android Motion Photo, and ZIP archiving, see the **[Apple Shortcuts & API Wiki](https://github.com/gmliy/Aclex/wiki/苹果快捷指令与API指南)**.

## Architecture & Docs

Runs **7 streamlined containers** by default: `web` (Next.js 16), `api` (Go 1.26 with embedded `scheduler`), `parser` (Python 3.11 + FastAPI with embedded `media-worker`), `recorder` (isolated Go + FFmpeg livestream recorder), `postgres` (15), `redis` (7), and `docker-socket-proxy` (read-only).

- Developer docs: [Architecture](docs/ARCHITECTURE.md) · [REST API](docs/API.md) · [OpenAPI](packages/contracts/openapi.yaml) · [Development](docs/DEVELOPMENT.md) · [Changelog](CHANGELOG.md)

## Security & Acknowledgements

This project does not bypass DRM or paywalls. Only parse, download, and record content you have the right to access.

Built with [yt-dlp](https://github.com/yt-dlp/yt-dlp), [gallery-dl](https://github.com/mikf/gallery-dl), [FFmpeg](https://ffmpeg.org), [Deno](https://github.com/denoland/deno), and [Next.js](https://github.com/vercel/next.js). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
