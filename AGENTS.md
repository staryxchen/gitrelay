# AGENTS.md

本文件面向参与 `gitrelay` 开发的 AI 编程助手与维护者，定义不可破坏的架构边界、本地验证命令与提交流程。完整设计取舍见 [docs/design.md](docs/design.md)。

## 项目定位

`gitrelay` 是面向低配个人 VPS 的无状态 GitHub Git Smart HTTP 中继，仅使用 Go 标准库（零第三方依赖），通过流式转发加速受限网络环境下的 Git 操作。它不是开放代理、不是 HTTP `CONNECT` 隧道，也不是 GitHub 网页或文件镜像。

## 仓库结构

- `gitrelay/`：全部 Go 源码与测试（`package main`，含目标路径解析、公网 IP 固定拨号、流式处理器、指标与真实 `git-http-backend` 集成测试）。
- `deploy/`：原生 `systemd` 服务单元、宿主机 Caddy 2 配置模板与环境变量示例。
- `scripts/`：本地统一校验（`check.sh`）、多架构静态构建（`build-release.sh`）、Release 发布（`publish-release.sh`）、公网/回环端到端校验（`verify-e2e.sh`），以及宿主机白名单与健康诊断运维（`ops.sh`）。
- `.githooks/`：原生 Git Hook（`pre-commit`），提交前自动调用 `scripts/check.sh --fast`。
- `docs/`：使用、部署运维与架构决策文档。
- `.github/workflows/`：PR 门禁（`ci.yml`）、每日预发布（`nightly.yml`）与标签正式发布（`release.yml`）。

## 硬性约束（修改代码时不可破坏）

1. **零第三方依赖**：保持 `go.mod` 仅依赖 Go 标准库，未经明确讨论不引入外部 module。
2. **强制回环监听**：`LISTEN_ADDR` 必须校验为回环地址（`127.0.0.1`、`::1` 或 `localhost`）。不要在 Go 进程内实现登录鉴权或公网暴露，公网访问控制与 TLS 统一由前置反代负责。
3. **无状态流式转发**：禁止引入本地磁盘缓存。响应必须使用 `sync.Pool` 固定缓冲逐块流式写出并及时 `Flush`；上下游压缩流原样透传，禁止在进程内解压或重压请求/响应体。
4. **严格目标与协议边界**：
   - 仅放行校验通过的 `https://github.com:443` Git Smart HTTP 端点。默认只读，拒绝 `git-receive-pack`、Release、Archive、Raw、Git LFS、`api.github.com`、`raw.githubusercontent.com` 等路径。`ENABLE_PUSH=true` 时额外放行 `GET /info/refs?service=git-receive-pack` 与 `POST /git-receive-pack`，且启动时要求 `ENABLE_AUTH_PASSTHROUGH=true`。`ENABLE_RELEASE_DOWNLOAD=true`（默认 `false`）时额外放行 `GET`/`HEAD` 的公开 Release 下载路径（`/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>` 与 `/https://github.com/<owner>/<repo>/releases/latest/download/<asset>`）；`ENABLE_ARCHIVE_DOWNLOAD=true`（默认 `false`）时额外放行 `GET`/`HEAD` 的公开 Archive 下载路径（`/https://github.com/<owner>/<repo>/archive/...` 且后缀为 `.tar.gz` 或 `.zip`）；`ENABLE_RAW_DOWNLOAD=true`（默认 `false`）时额外放行 `GET`/`HEAD` 的公开 Raw 文件下载路径（`/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path...>` 至少 4 段、`/https://github.com/<owner>/<repo>/raw/<ref>/<path...>` 至少 5 段与直接改写至 `raw.githubusercontent.com` 的 `/https://github.com/<owner>/<repo>/blob/<ref>/<path...>` 至少 5 段，最多 32 段且规范化路径不超过 1024 字节，不代理 HTML 且上游重定向至 `/blob/` 仍拒绝），均拒绝查询参数、`.git` 后缀、`..` 与编码穿越（未开启时合法路径返回 `403`、非法路径返回 `400`）。`ENABLE_LFS=true`（默认 `false`）时额外放行只读 Git LFS 代理：`POST /<owner>/<repo>[.git]/info/lfs/objects/batch`（无查询参数，`Content-Type` 经 `mime.ParseMediaType` 校验为 `application/vnd.git-lfs+json`，拒绝压缩请求体，请求体上限 `1 MiB`，以令牌流严格校验顶层 JSON 键并拒绝重复键、大小写/转义变体及尾随令牌，仅放行单个精确键 `"operation": "download"` 经规范化重新序列化后转发上游，对任意精确或变体 `"operation": "upload"` 无条件返回 `403`，向上游发送 `Accept-Encoding: identity`，HTTP `200` 未压缩响应上限 `4 MiB`，拒绝 `actions` 中除 `"download"` 外的任意键并对全部 `objects[].actions.download.href` 失败关闭校验与改写）及 `GET /https://<lfs-storage-host>/<path>?<query>`（支持 `Range`/`If-Range`，不支持 `PUT` 上传与非白名单存储主机）。`ENABLE_RELEASE_METADATA=true`（默认 `false`）时额外放行无请求体的 `GET`/`HEAD` 公开只读 `https://api.github.com/repos/<owner>/<repo>` 元数据路径（仅限 `/releases`、`/releases/latest`、`/releases/tags/<tag>`、`/releases/<id>` 数字 ID 与 `/tags`，拒绝 `.git` 后缀、路径穿越、控制字符与写方法，仅在 `/releases` 与 `/tags` 允许正整数 `per_page` 与 `page` 查询键；未开启时合法路径返回 `403`、非法路径返回 `400`；流式响应复用 32 KiB 缓冲池且硬上限 `4 MiB`，不改写 JSON 正文）。
   - `CONNECT` 与非允许方法必须在限流和并发槽之前直接返回 `405 Method Not Allowed`（默认 `Allow: GET, POST`；开启 `ENABLE_RELEASE_DOWNLOAD=true`、`ENABLE_ARCHIVE_DOWNLOAD=true`、`ENABLE_RAW_DOWNLOAD=true` 或 `ENABLE_RELEASE_METADATA=true` 时 `Allow: GET, HEAD, POST`，且仅对应已开启的路由放行 `HEAD`，`/healthz`、`/metrics` 与所有 Git Smart HTTP 路径的 `HEAD` 均在限流和并发槽之前返回 `405`）。通过顶层方法检查后，`parseTarget` 对已识别路由但 HTTP 方法不匹配的请求同样返回 `405 Method Not Allowed` 及按路由收敛的 `Allow` 头（如 `info/refs` 与 LFS 对象下载仅 `GET`、`git-upload-pack` / `git-receive-pack` / LFS batch 仅 `POST`、已开启的公开下载与元数据路由为 `GET, HEAD`、未开启时为 `GET`）；对裸仓库路径、`info/refs` 缺失/非法 `service` 查询与非法主机/协议，返回随当前已开启能力动态调整的 `400` 提示信息。
   - 上游拨号必须先解析全部 DNS 记录，拒绝任意非公网地址后直连数字 IP，防止 DNS rebinding 与 SSRF；默认仅允许 `github.com:443`，开启 `ENABLE_RELEASE_DOWNLOAD=true` 时额外允许 `release-assets.githubusercontent.com:443` 与 `objects.githubusercontent.com:443`，开启 `ENABLE_ARCHIVE_DOWNLOAD=true` 时额外允许 `codeload.github.com:443`，开启 `ENABLE_RAW_DOWNLOAD=true` 时额外允许 `raw.githubusercontent.com:443`，开启 `ENABLE_LFS=true` 时额外允许 `objects.githubusercontent.com:443`、`github-cloud.githubusercontent.com:443`、`github-cloud.s3.amazonaws.com:443` 与 `media.githubusercontent.com:443`，开启 `ENABLE_RELEASE_METADATA=true` 时额外允许 `api.github.com:443`。
   - Git Smart HTTP、Git LFS 与 `api.github.com` 元数据代理不在服务端跟随上游重定向：仅 `GET /info/refs?service=git-upload-pack` 的 `301`、`302`、`307`、`308`，且单个 `Location` 经 `parseRedirectTarget` 校验后仍是 `https://github.com` 只读路径时，改写为中继根相对路径返回；`parseRedirectTarget` 固定以 `allowPush=false` 校验 `Location`；`git-receive-pack`、LFS 与 `api.github.com` 路径的 `3xx` 重定向（不含无 `Location` 头的 `api.github.com` 元数据及 Release、Archive、Raw、LFS 对象下载的 `304 Not Modified` 条件缓存响应；对象下载与元数据路径均透传 `If-None-Match` 与 `If-Modified-Since`）返回 `502`（`error_kind="upstream_redirect"`）；源站相对路径只拼接 `https://github.com`，不使用 `url.ResolveReference`；自环、跨主机、`POST` 及其他 `3xx` 返回 `502`；禁止为重放跳转而缓冲 `POST` 请求体。
   - 公开 Release、Archive 与 Raw 下载路径仅在服务端循环跟随最多 2 跳 `301`、`302`、`307`、`308`：每跳经 `parseDownloadRedirectTarget` 按各自隔离的白名单 `https` 主机校验（Release 仅限 `github.com` / `release-assets.githubusercontent.com` / `objects.githubusercontent.com`，Archive 仅限 `github.com` / `codeload.github.com`，Raw 仅限 `github.com` / `raw.githubusercontent.com` 且要求空查询字符串，跳向 `raw.githubusercontent.com` 时同样经 `parseRawHostPath` 校验并规范化路径，无显式端口、无用户信息、无片段、无多重编码路径穿越），每跳均走公网 IP 固定拨号器，且无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启均绝不发送 `Authorization` 或 `Cookie`，也不透传 `WWW-Authenticate`；超跳数、自环或非法目标返回 `502` 且日志不记录 `Location` 或签名查询参数。
   - 只读 Git LFS 对象存储下载路径（`objects.githubusercontent.com` / `github-cloud.githubusercontent.com` / `github-cloud.s3.amazonaws.com` / `media.githubusercontent.com`）与 batch 响应中的 `href` 均须通过 `https`、无用户信息/显式端口/片段及 `hasSafeAssetPath` 路径安全校验，任一非法 `href` 立即返回 `502` 且绝不拨号；对象存储下载请求无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启均绝不发送 `Authorization` 或 `Cookie`，也不透传 `WWW-Authenticate` 或 `Set-Cookie`，且日志严禁记录对象路径、`href` 或预签名查询参数。
5. **零服务端凭据**：绝不在服务端配置或存储常驻 GitHub PAT。私有仓库读取（含 `ENABLE_LFS=true` 时的 `github.com` LFS batch 请求）与可选 `git push` 共用默认关闭的 `ENABLE_AUTH_PASSTHROUGH`（默认 `false`）：默认关闭时剥离 `Authorization` 与 `WWW-Authenticate`，并在 Git Smart HTTP / LFS batch 收到上游 `401` 时返回 `403`（`authentication passthrough is disabled on this relay`）且记录 `error_kind="feature_disabled"`；开启后按需透传客户端 `Authorization`（仅限 `https://github.com`）与上游 `401` `WWW-Authenticate`。公开 Release/Archive/Raw 下载、所有 LFS 对象存储主机及公开 Release/Tag 元数据（`ENABLE_RELEASE_METADATA`）无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启均严格剥离 `Authorization`、`Cookie`、`WWW-Authenticate` 与 `Set-Cookie`（不改写其上游 `401`）。`ENABLE_PUSH=true` 在启动时要求 `ENABLE_AUTH_PASSTHROUGH=true`。严禁把 `Authorization` 或 `Cookie` 写入任何日志或错误响应。
6. **O(1) 轻量观测**：结构化 JSON 日志不输出原始 URL、查询参数与请求头；`/metrics` 仅暴露固定 `atomic.Int64` 标量，禁止引入按仓库或 IP 展开的高基数标签。
7. **禁止泄露私有环境信息**：仓库代码、文档、脚本、测试、PR 与 Issue 中严禁出现真实个人域名、VPS IP、白名单出口 IP、自定义 SSH 端口或凭据，统一使用 `relay.example.com` 与 `<ALLOWED_CLIENT_IP>` 占位。

## 本地构建、测试与冒烟验证

依赖环境为 Go 1.26 或更新版本、本机 `git`（需包含 `git-http-backend`），以及本机 `shellcheck`。全部测试离线运行，不依赖公网 GitHub。

### Git 预提交钩子与统一本地校验

首次克隆仓库后，可执行一次以下命令启用仓库内置的原生 Git `pre-commit` 钩子（零第三方依赖，仅依赖 Git、Bash 与 Go）：

```sh
git config core.hooksPath .githooks
```

`.githooks/pre-commit` 会在每次 `git commit` 前调用 `./scripts/check.sh --fast`，仅执行快速静态检查（`gofmt`、`go vet ./...` 与 `scripts/*.sh`、`.githooks/*` 的 `bash -n` 语法校验），避免在提交阶段运行耗时的竞态测试。

推送前推荐使用统一校验脚本一次运行完整本地检查：

```sh
./scripts/check.sh
```

本地检查与 `.github/workflows/ci.yml` 的对应关系：

- `./scripts/check.sh --fast`：执行 `gofmt -l .`（失败时输出 `gofmt -d .`）、`go vet ./...`、`bash -n`（`scripts/*.sh` 与 `.githooks/*`），对应 `test` 与 `build` job 中的快速静态检查。
- `./scripts/check.sh`：在上述快速检查基础上继续执行 `go test -race -count=1 ./...`、`./scripts/test-ops.sh`、`./scripts/test-verify-e2e.sh` 与 Linux 静态构建，覆盖 `test` 与 `build` job 的核心验证。
- 额外 CI 静态检查：`shellcheck -x scripts/*.sh .githooks/*`、`actionlint`（`build` job）以及 `govulncheck`（`vulncheck` job）。

### 单元测试、竞态检测与静态构建

如需分步手动执行各项本地校验（`test -z "$(gofmt -l .)"` 在存在未格式化文件时返回非零退出码；执行 `./scripts/check.sh --fast` 会在格式不一致时输出完整 `gofmt -d .` diff 并返回非零退出码）：

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race -count=1 ./...
for script in scripts/*.sh .githooks/*; do if [ -f "$script" ]; then bash -n "$script"; fi; done
shellcheck -x scripts/*.sh .githooks/*
./scripts/test-ops.sh
./scripts/test-verify-e2e.sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/gitrelay ./gitrelay
```

集成测试会在临时目录用本机 `git` 与 `git-http-backend` 创建 60 分支仓库，覆盖真实 `git clone`、增量 `git fetch`、`Content-Encoding: gzip` 请求体转发、私有仓库先收到 `401` 再凭据重试得到 `200` 的透传（`credential.helper`）、默认关闭时的凭据剥离、日志零泄漏校验，以及默认 `git push` 拦截。开启 `ENABLE_PUSH` 后，另有 HTTP/2 上游上的已知长度与分块 `git push`、错误 PAT、`413` 和 `git-receive-pack` 重定向拒绝。

### 本地回环冒烟检查

使用自定义回环端口启动二进制：

```sh
LISTEN_ADDR=127.0.0.1:18080 ./bin/gitrelay
```

在另一终端执行基础检查：

```sh
LISTEN_ADDR=127.0.0.1:18080 ./bin/gitrelay healthcheck
curl -i -X CONNECT http://127.0.0.1:18080/github.com:443
curl -s http://127.0.0.1:18080/metrics
```

预期结果：

- `healthcheck` 退出码为 `0`。
- `CONNECT` 返回 `405 Method Not Allowed` 且包含 `Allow: GET, POST`。
- `/metrics` 返回固定 `gitrelay_*` Prometheus 文本指标。

若需直接验证含真实上游拉取的端到端链路，可在启动服务后执行：

```sh
./scripts/verify-e2e.sh http://127.0.0.1:18080
```

## 分支与 PR 规范

- 基于最新 `main` 拉取功能分支开发（命名使用 `feat/...`、`fix/...`、`docs/...`、`ci/...`），禁止直接推送 `main`。
- 每个 PR 保持单一可验证主题，合入前须通过全部 CI 检查。
- 若变更涉及新的安全边界、资源策略或协议行为取舍，必须在同一 PR 中同步更新 [docs/design.md](docs/design.md)。
