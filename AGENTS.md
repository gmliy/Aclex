# 服务器构建规则（所有 AI 必须遵守）

这台服务器只有 2 核 / 2GB 内存，还跑着 Aclex、代理、下载等常驻服务。

- 禁止在服务器上本地构建 Docker 镜像：不要运行 `docker build`、`docker compose build`、`docker buildx bake`，也不要用 `docker compose up --build` 部署。
- 部署流程：改完代码提交并推送到 GitHub，等 GitHub Actions 的 Publish images 工作流构建完镜像推到 GHCR 后，服务器只执行拉取镜像并重启容器（`docker compose pull` + `docker compose up -d`）。
- 如果代码还没提交、Actions 不可用、或拉取镜像失败：停下来问用户，不要自己改成本地构建。
- 禁止并行编译多个服务。跑测试或编译前先看负载和可用内存（`uptime`、`free -h`），负载高或可用内存低于 500MB 时不要启动重活，先报告用户。
- 不要为了验证部署效果而在服务器上构建；用 Actions 构建结果和拉取后的容器健康检查验证。
