# Aclex 本地开发说明

## 本地依赖要求

- Go 1.26+
- Python 3.11+（需本机安装 `ffmpeg`、`ffprobe`）
- Node.js 20.9+（Next.js 16 要求，推荐 Node 22）
- PostgreSQL 15+
- Redis 7+

## 本地开发流程

1. 复制环境变量模板并修改占位密钥：
   ```bash
   cp .env.example .env
   ```
2. 按顺序应用全部数据库迁移（所有迁移均幂等）：
   ```bash
   for f in migrations/*.up.sql; do
     psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$f"
   done
   ```
   若已通过 Docker Compose 启动了 PostgreSQL，可直接执行 `make migrate`。
3. 编译并运行 Go 服务（`aclex-api` 默认内嵌 `scheduler` 调度协程；如需禁用可设 `EMBED_SCHEDULER=false`）：
   ```bash
   make build
   ./bin/aclex-api
   ```
4. 启动 Python Parser 服务（容器内由 `entrypoint.py` 同时托管 `media-worker`；本地开发可直接用 `uvicorn`）：
   ```bash
   cd services/parser && pip install -r requirements.txt
   uvicorn app.main:app --host 127.0.0.1 --port 8090
   ```
5. 启动前端开发服务器：
   ```bash
   cd apps/web && npm ci && npm run dev
   ```

## 运行测试与检查

```bash
# Go 静态检查与单元测试
go vet ./apps/...
go test -v ./apps/...

# Python 语法检查与单元测试
python3 -m compileall -q services
PYTHONPATH=services/parser pytest -v tests/python/test_aclex.py

# 前端类型检查与生产构建
cd apps/web && npm ci && npm run typecheck && npm run build
```

## 扩展新平台适配器

1. 在 `services/parser/adapters/platforms/{video|image|live}/<platform>/adapter.py` 中继承 `BasePlatformAdapter`。
2. 声明 `code`、`domains`、`engine_name`、`capabilities`。
3. 在 `services/parser/app/registry.py` 注册适配器，并在 `migrations/` 新增幂等迁移脚本（`ON CONFLICT (code) DO NOTHING`）及在 `compose.yaml` 中挂载。
4. 在 `tests/python/test_aclex.py` 中补充域名匹配与解析单元测试。
