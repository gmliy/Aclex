# Third-Party Notices

Aclex itself is licensed under the MIT License (see [LICENSE](LICENSE)).
It builds on the open-source components below, each under its own license.
Thanks to their authors and maintainers.

本项目自身采用 MIT 许可证（见 [LICENSE](LICENSE)），以下第三方组件各按其
自身许可证使用，感谢其作者与维护者。

## Media tools（媒体工具）

| Component | Used for | License | Project |
| :--- | :--- | :--- | :--- |
| yt-dlp | Video parsing and downloading | Unlicense | https://github.com/yt-dlp/yt-dlp |
| yt-dlp-ejs | YouTube challenge solving for yt-dlp | Unlicense (bundles MIT / ISC parts) | https://github.com/yt-dlp/ejs |
| gallery-dl | Image/gallery parsing and downloading | GPL-2.0 | https://github.com/mikf/gallery-dl |
| FFmpeg | Live recording, segment merging, covers | GPL-2.0-or-later AND LGPL-2.1-or-later (distribution builds, see note) | https://ffmpeg.org |
| Deno | JavaScript runtime for yt-dlp | MIT | https://github.com/denoland/deno |

## Backend（后端）

| Component | Used for | License | Project |
| :--- | :--- | :--- | :--- |
| Go | API / scheduler / recorder services | BSD-3-Clause | https://go.dev |
| golang-jwt | JWT signing and verification | MIT | https://github.com/golang-jwt/jwt |
| google/uuid | UUID generation | BSD-3-Clause | https://github.com/google/uuid |
| pgx | PostgreSQL driver | MIT | https://github.com/jackc/pgx |
| go-redis | Redis client | BSD-2-Clause | https://github.com/redis/go-redis |
| golang.org/x/crypto | Password hashing and crypto | BSD-3-Clause | https://pkg.go.dev/golang.org/x/crypto |
| Python | Parser / media-worker services | PSF License | https://www.python.org |
| FastAPI | Parser HTTP API | MIT | https://github.com/fastapi/fastapi |
| Uvicorn | ASGI server | BSD-3-Clause | https://github.com/encode/uvicorn |
| Pydantic | Data validation | MIT | https://github.com/pydantic/pydantic |
| redis-py | Redis client | MIT | https://github.com/redis/redis-py |
| HTTPX | HTTP client | BSD-3-Clause | https://github.com/encode/httpx |
| curl_cffi | Browser TLS/JA3 impersonation HTTP client | MIT | https://github.com/lexiforest/curl_cffi |
| PostgreSQL | Database | PostgreSQL License | https://www.postgresql.org |
| Redis (7.2) | Task queue and events | BSD-3-Clause | https://redis.io |
| Docker Socket Proxy | Read-only Docker API proxy for container stats | Apache-2.0 | https://github.com/Tecnativa/docker-socket-proxy |

## Frontend（前端）

| Component | Used for | License | Project |
| :--- | :--- | :--- | :--- |
| Next.js | Admin UI framework | MIT | https://github.com/vercel/next.js |
| React / React DOM | UI library | MIT | https://github.com/facebook/react |
| Tailwind CSS | Styling | MIT | https://github.com/tailwindlabs/tailwindcss |
| Lucide (lucide-react) | Icons | ISC (portions from Feather, MIT) | https://github.com/lucide-icons/lucide |
| clsx | Class name helper | MIT | https://github.com/lukeed/clsx |
| tailwind-merge | Class name merging | MIT | https://github.com/dcastil/tailwind-merge |
| Node.js | Web runtime | MIT | https://nodejs.org |

## External services（外部服务，未随本项目分发）

| Component | Used for | License | Project |
| :--- | :--- | :--- | :--- |
| OpenList | Optional cloud-drive storage backend, deployed separately by the user; Aclex only talks to its HTTP API | AGPL-3.0 | https://github.com/OpenListTeam/OpenList |

## Notes on GPL / LGPL components

- **gallery-dl** is licensed under the GNU General Public License v2.0.
  Aclex invokes it as a separate process and does not modify its source
  code. The full license text and source code are available at
  https://github.com/mikf/gallery-dl (see its `LICENSE` file).
- **FFmpeg** is used as the unmodified distribution package (Alpine Linux
  and Debian builds, installed via `apk` / `apt` in the Dockerfiles). Those
  builds enable GPL components (such as libx264), so the resulting binaries
  are licensed under GPL-2.0-or-later together with LGPL-2.1-or-later parts,
  as declared by the distributions. Aclex invokes FFmpeg as a separate
  process and does not modify its source code. Source code is available at
  https://ffmpeg.org/download.html and from the Alpine / Debian source
  packages. FFmpeg is a trademark of Fabrice Bellard, originator of the
  FFmpeg project.
- If you redistribute Aclex's Docker images, the GPL/LGPL obligations for
  the bundled gallery-dl and FFmpeg binaries apply to those components;
  corresponding source is available from the links above.

Transitive dependencies of the components above are covered by their own
licenses; see each project's repository and the package lockfiles
(`go.sum`, `apps/web/package-lock.json`) for the full list.
