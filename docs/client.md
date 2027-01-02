# 客户端使用指南

将文档中的 `relay.example.com` 替换为你自己的中继域名。

## 1. 基础用法

在目标 GitHub 仓库地址前直接拼接中继域名（带或不带 `.git` 后缀均可）：

```sh
git clone https://relay.example.com/https://github.com/OWNER/REPO
git clone https://relay.example.com/https://github.com/OWNER/REPO.git
git -C REPO fetch --prune
```

已有本地仓库可直接切换 `origin` 地址：

```sh
git -C REPO remote set-url origin https://relay.example.com/https://github.com/OWNER/REPO
```

白名单客户端可通过 `GET /` 直接查看当前中继实例已开启的能力清单（`clone_fetch`、`auth_passthrough`、`push`、`release_download`、`archive_download`、`raw_download`、`lfs`、`release_metadata`、`repo_allowlist`、`repo_blocklist`，其中仓库策略仅展示 `enabled`/`disabled` 开关状态而不泄露具体规则）与常用命令模板，也可用于快速验证出口 IP 白名单是否已生效（浏览器打开根地址同样可读；若服务端显式设置了 `ENABLE_LANDING_PAGE=false`，则根路径返回 `400`）：

```sh
curl -fsS https://relay.example.com/
```

## 2. 全局透明加速（insteadOf 与 pushInsteadOf）

如果希望继续使用原始 `https://github.com/...` 地址，而让底层 `git` 自动改写为走中继：

```sh
git config --global url."https://relay.example.com/https://github.com/".insteadOf "https://github.com/"
```

若只想加速特定组织或用户的仓库，可收窄前缀：

```sh
git config --global url."https://relay.example.com/https://github.com/ORG/".insteadOf "https://github.com/ORG/"
```

当服务端保持默认只读（未开启 `git push`）时，可叠加 `pushInsteadOf`，让拉取走中继而推送直连 `github.com`（或用 SSH 地址直连）：

```sh
git config --global url."https://relay.example.com/https://github.com/".insteadOf "https://github.com/"
git config --global url."https://github.com/".pushInsteadOf "https://github.com/"
```

需要取消透明改写时执行：

```sh
git config --global --unset-all url."https://relay.example.com/https://github.com/".insteadOf
git config --global --unset-all url."https://github.com/".pushInsteadOf
```

## 3. 私密仓库与 git push 凭据配置

`gitrelay` 服务端不保存任何 GitHub PAT。访问私密仓库需服务端开启 `ENABLE_AUTH_PASSTHROUGH=true`，`git push` 需服务端同时开启 `ENABLE_PUSH=true`（服务端配置见 [服务端部署与运维](server.md)）。

首次请求私密仓库或执行 `git push` 时，GitHub 返回的 `401` 与 `WWW-Authenticate` 会经中继原样传回本地 `git`。注意 `git` 按**外层主机名**（`relay.example.com`）查询凭据辅助器，而不是 `github.com`。令牌建议使用最小权限 Fine-grained PAT：只读拉取仅勾选目标仓库 `Contents: Read-only`，需要推送时勾选 `Contents: Read and write`。

按使用场景选择以下任一种配置方式：

- **桌面端或交互式凭据辅助器**：为 `https://relay.example.com` 绑定系统钥匙串或内存缓存辅助器（如 macOS 的 `osxkeychain`、Windows 的 `manager`、Linux 的 `libsecret` 或 `cache`）。由于 Git 按列表依次执行 `credential.helper`，先用 `--replace-all` 写入空值 `''` 可清空继承的全局与主机级辅助器，再通过 `--add` 追加中继辅助器。首次 `git clone` 弹出提示时，用户名填 `x-access-token`，密码填 PAT：

```sh
git config --global --replace-all credential.https://relay.example.com.helper ''
git config --global --add credential.https://relay.example.com.helper cache
git clone https://relay.example.com/https://github.com/OWNER/PRIVATE_REPO
```

- **复用本地 `gh` CLI 登录态**：因为 `gh auth login` 默认将令牌保存在 `github.com` 名下，可通过内联函数指定查询 `host=github.com`，并只保留 `username=` 与 `password=` 行（避免输出中的 `host=github.com` 覆盖外层中继域名）。先执行 `--replace-all ''` 再 `--add`，可清空继承辅助器并避免重复执行或在 `cache` 与 `gh` 之间切换时触发多值配置报错：

```sh
git config --global --replace-all credential.https://relay.example.com.helper ''
git config --global --add credential.https://relay.example.com.helper \
  '!f() { [ "$1" = get ] && printf "%s\n" protocol=https host=github.com "" | gh auth git-credential get | grep -E "^(username|password)="; }; f'
```

- **CI 或脚本无交互内存辅助器**：通过 `GIT_TERMINAL_PROMPT=0` 禁用终端提示，先传空值 `-c credential.https://relay.example.com.helper=` 清空继承的辅助器（避免 `credential fill` 被旧凭据遮蔽，也避免 `credential approve` 将临时令牌写入磁盘），再用单引号包裹 `-c` 从环境变量读取 PAT，防止密钥展开到命令行历史或写入 `.git/config`：

```sh
export GITHUB_PAT="<MINIMAL_SCOPE_PAT>"
GIT_TERMINAL_PROMPT=0 git \
  -c credential.https://relay.example.com.helper= \
  -c 'credential.https://relay.example.com.helper=!f() { [ "$1" = get ] && printf "%s\n" "username=x-access-token" "password=${GITHUB_PAT}"; }; f' \
  clone https://relay.example.com/https://github.com/OWNER/PRIVATE_REPO
```

不要将明文 PAT 写入外层地址（`https://user:<PAT>@relay.example.com/...`）、内层 GitHub URL 或全局 `http.extraHeader`，否则凭据容易落盘或在错误日志与终端历史中泄露。相关安全边界取舍见 [架构设计与核心取舍（ADR-5）](design.md#adr-5-零服务端凭据原则与标准-http-认证透传)。

## 4. 常见工具链适配

### Git 子模块（`git submodule`）

`.gitmodules` 中使用 `https://github.com/...` 的子模块会自动继承全局 `url.<relay>.insteadOf` 配置。

### Go 模块拉取（`go get`）

当为私有仓库设置了 `GOPRIVATE=github.com/ORG/*` 时，`go` 会直接调用本机 `git` 拉取代码，自动复用上述 `insteadOf` 与 `credential.helper`。

### 公开 GitHub Release 资产流式下载（需服务端开启 `ENABLE_RELEASE_DOWNLOAD=true`）

直接在中继域名后拼接原始公开 Release 资产地址（支持 `/releases/download/<tag>/<asset>`、`/releases/latest/download/<asset>`、`HEAD` 探测、`Range` 断点续传与基于 `If-None-Match` / `If-Modified-Since` 的 `304 Not Modified` 条件缓存；仅限公开资产，不支持私有 Release）。其中 `/releases/download/<tag>/<asset>` 支持含 `/` 的多段标签与 `%2F` 编码标签（如 `pkg/v1.0.0` 或 `pkg%2Fv1.0.0`，服务端会将 `%2F` 规范化为 `/`），展开后路径总段数不超过 16 段且规范化路径不超过 512 字节，`<asset>` 不允许包含 `%2F`；`/releases/latest/download/<asset>` 仍严格限定为 6 段：

```sh
curl -f -C - -o asset.tar.xz \
  https://relay.example.com/https://github.com/OWNER/REPO/releases/download/TAG/asset.tar.xz
curl -f -C - -o asset.tar.xz \
  https://relay.example.com/https://github.com/OWNER/REPO/releases/download/pkg/v1.0.0/asset.tar.xz
curl -f -C - -o asset.tar.xz \
  https://relay.example.com/https://github.com/OWNER/REPO/releases/download/pkg%2Fv1.0.0/asset.tar.xz
curl -fI \
  https://relay.example.com/https://github.com/OWNER/REPO/releases/latest/download/asset.tar.xz
```

### 公开 GitHub Archive 源码包流式下载（需服务端开启 `ENABLE_ARCHIVE_DOWNLOAD=true`）

直接在中继域名后拼接公开仓库的 `/archive/...` 地址（后缀支持 `.tar.gz` 与 `.zip`，支持分支、标签、多级分支名及 commit SHA，支持 `If-None-Match` / `If-Modified-Since` 的 `304 Not Modified` 条件缓存；仅限公开仓库，由 `codeload.github.com` 实时打包，不支持断点续传）：

```sh
curl -f -o source.tar.gz \
  https://relay.example.com/https://github.com/OWNER/REPO/archive/refs/tags/TAG.tar.gz
curl -f -o commit.zip \
  https://relay.example.com/https://github.com/OWNER/REPO/archive/COMMIT_SHA.zip
```

### 公开 GitHub Raw 文件流式下载（需服务端开启 `ENABLE_RAW_DOWNLOAD=true`）

直接在中继域名后拼接公开仓库的 `raw.githubusercontent.com`、`github.com/.../raw/...` 或 `github.com/.../blob/...` 地址（`/blob/` 会直接改写为 `raw.githubusercontent.com` 原始文件拉取，跳过一次上游跳转且不代理 HTML 页面；支持 `GET`/`HEAD`、`Range` 断点续传、`If-None-Match` / `If-Modified-Since` 的 `304 Not Modified` 条件缓存与最多 2 跳服务端重定向跟随，无需在 `curl` 中启用 `-L`；拒绝查询参数、`.git` 后缀与其他 GitHub 网页路径；仅限公开仓库，绝不转发 `Authorization` 或 `Cookie`）：

```sh
curl -fsS \
  https://relay.example.com/https://raw.githubusercontent.com/OWNER/REPO/main/scripts/install.sh
curl -fsS \
  https://relay.example.com/https://github.com/OWNER/REPO/raw/main/scripts/install.sh
curl -fsS \
  https://relay.example.com/https://github.com/OWNER/REPO/blob/main/scripts/install.sh
```

### Git LFS 只读拉取（需服务端开启 `ENABLE_LFS=true`）

当服务端开启 `ENABLE_LFS=true` 后，客户端按常规方式通过中继克隆或拉取包含 Git LFS 资产的公开仓库即可；服务端会自动代理 `POST /info/lfs/objects/batch`、将响应中的 `actions.download.href` 改写为中继地址，并流式转发白名单对象存储（`objects.githubusercontent.com`、`github-cloud.githubusercontent.com`、`github-cloud.s3.amazonaws.com`、`media.githubusercontent.com`）的下载流量（支持 `Range` 断点续传与 `If-None-Match` / `If-Modified-Since` 的 `304 Not Modified` 条件缓存）。克隆私密 LFS 仓库需服务端同时开启 `ENABLE_AUTH_PASSTHROUGH=true`，客户端沿用第 3 节的本地 `credential.helper`，凭据仅在 batch 请求阶段发往 `github.com`，对象存储下载跳会自动剥离 `Authorization` 与 `Cookie`。本功能为只读模式，不支持 LFS 上传推送：

```sh
git lfs install
git clone https://relay.example.com/https://github.com/OWNER/REPO.git
git -C REPO lfs pull
```

### 公开 Release/Tag 元数据 API 查询（需服务端开启 `ENABLE_RELEASE_METADATA=true`）

仅限公开仓库，支持无请求体的 `GET`/`HEAD` 访问 `api.github.com/repos/OWNER/REPO` 下的 `/releases`、`/releases/latest`、`/releases/tags/<tag>`、`/releases/ID` 与 `/tags`（仅 `/releases` 与 `/tags` 支持正整数 `per_page` 与 `page`）。其中 `/releases/tags/<tag>` 支持含 `/` 的多段标签与 `%2F` 编码标签（如 `pkg/v1.0.0` 或 `pkg%2Fv1.0.0`，服务端会将 `%2F` 规范化为 `/`），展开后路径总段数不超过 16 段且规范化路径不超过 512 字节。无论是否开启 `ENABLE_AUTH_PASSTHROUGH`，该路径均绝不转发 `Authorization` 或 `Cookie`；响应体上限 `4 MiB` 且不改写 JSON 中的 `browser_download_url`。

响应会透传 `ETag`、`Last-Modified`、`X-RateLimit-Limit`、`X-RateLimit-Remaining`、`X-RateLimit-Reset`、`Retry-After` 与原样 `Link` 分页头：建议配合 `If-None-Match` / `If-Modified-Since`（支持 `304 Not Modified`）与 `X-RateLimit-*` / `Retry-After` 控制轮询频率，以节省未认证 API 配额（共享 VPS 出口 IP 每小时 60 次）；由于 `Link` 中的分页 URL 保持原始 `https://api.github.com/...` 未改写，受限网络客户端继续翻页时请在 `Link` 中的目标 URL 前拼接中继前缀 `https://relay.example.com/`：

```sh
curl -fsS https://relay.example.com/https://api.github.com/repos/OWNER/REPO/releases/latest
curl -fsS https://relay.example.com/https://api.github.com/repos/OWNER/REPO/releases/tags/pkg/v1.0.0
curl -fsS https://relay.example.com/https://api.github.com/repos/OWNER/REPO/releases/tags/pkg%2Fv1.0.0
curl -fsS "https://relay.example.com/api.github.com/repos/OWNER/REPO/tags?per_page=10&page=1"
```

### 边界提醒

`gitrelay` 默认仅代理 Git Smart HTTP；公开 Release 资产下载、公开 Archive 源码包下载、公开 Raw 文件下载、只读 Git LFS 代理与公开 Release/Tag 元数据 API 需服务端分别显式开启 `ENABLE_RELEASE_DOWNLOAD=true`、`ENABLE_ARCHIVE_DOWNLOAD=true`、`ENABLE_RAW_DOWNLOAD=true`、`ENABLE_LFS=true` 与 `ENABLE_RELEASE_METADATA=true`。未开启对应开关时，上述合法路径的请求统一返回 `403`（`HEAD` 在未开启对应能力时返回 `405`）。

## 5. 端到端自检与常见报错排查

白名单客户端机器可直接运行仓库自带的 `scripts/verify-e2e.sh` 一次性校验公开克隆（不带 `.git` / 带 `.git` / 浅克隆）、`/healthz` 与 `/metrics` 公网隐藏、`CONNECT`、`GET /` 能力说明页、归档/Release/Raw 下载、默认 Git LFS 与 Release/Tag 元数据拦截，以及默认只读推送拦截：

```sh
./scripts/verify-e2e.sh https://relay.example.com
```

服务端按 [服务端部署与运维](server.md) 开启可选能力后，可通过环境变量扩展同一脚本（填写不带 `.git` 后缀的 `OWNER/REPO`；脚本固定 `GIT_TERMINAL_PROMPT=0` 并复用本机 `credential.helper`）。默认情况下，凡是未设置的 `E2E_*` 变量都会触发对应的“默认关闭”边界断言；因此当服务端同时开启多项可选能力时，需一次性传入全部已开启能力对应的 `E2E_*` 变量，或添加 `--skip-disabled-checks` 仅校验目标单项能力：

- `E2E_REPO=OWNER/REPO`：覆盖默认公开克隆测试仓库（默认 `staryxchen/gitrelay`）；当服务端配置了 `ALLOWED_REPOS` / `BLOCKED_REPOS` 时，请设为白名单内的公开仓库。
- `E2E_LARGE_REPO=OWNER/REPO`（或传入 `--skip-large`）：覆盖第 3 步浅克隆测试仓库（默认 `golang/example`）；在 `ALLOWED_REPOS` 中继上可改为白名单内仓库，或传入 `--skip-large` 跳过浅克隆校验。
- `E2E_BLOCKED_REPO=OWNER/REPO`：验证 `ALLOWED_REPOS` / `BLOCKED_REPOS` 仓库拦截策略（须与 `E2E_REPO` 不同，大小写不敏感）；脚本会探测 `GET /https://github.com/<E2E_BLOCKED_REPO>.git/info/refs?service=git-upload-pack`，仅当返回 HTTP `403` 且响应体包含 `repository not allowed` 时通过。
- `E2E_PRIVATE_REPO=OWNER/REPO`：验证无凭据探针返回 `401` 与 `WWW-Authenticate`，随后完成浅克隆与 `fetch --prune`；未设置 `E2E_PUSH_REPO` 且未传 `--skip-disabled-checks` 时还会检查推送被只读边界拒绝。
- `E2E_PUSH_REPO=OWNER/REPO`：验证 `git push`，须与公开测试仓库 `E2E_REPO` 不同（可与 `E2E_PRIVATE_REPO` 指向同一可写私密测试仓库）。脚本会创建临时空提交并推送至 `refs/heads/gitrelay-e2e-<随机后缀>`，拉取确认后自动删除该分支；设置后仅向 `E2E_PUSH_REPO` 发送 `git-receive-pack`。
- `E2E_RELEASE_URL=https://github.com/OWNER/REPO/releases/...`：验证开启 `ENABLE_RELEASE_DOWNLOAD=true` 后的公开 Release 资产流式下载（支持多段斜杠标签如 `v1/sub/v1.0.0` 与 `%2F` 编码标签；不开启客户端 `-L` 重定向，依次校验服务端跟随后的 `HEAD 200`、`Range: bytes=0-63` 的 `206` 断点续传与携带查询参数返回 `400`）；未设置且未传 `--skip-disabled-checks` 时会检查默认关闭返回 `403`。
- `E2E_ARCHIVE_URL=https://github.com/OWNER/REPO/archive/...`：验证开启 `ENABLE_ARCHIVE_DOWNLOAD=true` 后的公开 Archive 源码包流式下载（不开启客户端 `-L` 重定向，依次校验服务端跟随后的 `HEAD 200`、`GET 200` 非空流与携带查询参数返回 `400`）；未设置且未传 `--skip-disabled-checks` 时会检查默认关闭返回 `403`。
- `E2E_RAW_URL=https://raw.githubusercontent.com/OWNER/REPO/REF/PATH`（或 `https://github.com/OWNER/REPO/raw/REF/PATH`、`https://github.com/OWNER/REPO/blob/REF/PATH`）：验证开启 `ENABLE_RAW_DOWNLOAD=true` 后的公开 Raw 文件流式下载（不开启客户端 `-L` 重定向，依次校验服务端跟随后的 `HEAD 200`、`GET 200` 非空响应或 `Range: bytes=0-63` 的 `206` 断点续传，以及携带查询参数返回 `400`）；未设置且未传 `--skip-disabled-checks` 时会检查默认关闭返回 `403`。
- `E2E_LFS_REPO=OWNER/REPO`：验证开启 `ENABLE_LFS=true` 后的只读 Git LFS 行为（校验 `upload` batch 返回 `403`、携带查询参数返回 `400`、`download` batch 返回 `200` 且将 `href` 改写为中继地址，以及白名单对象存储流式下载）；未设置且未传 `--skip-disabled-checks` 时会检查默认关闭返回 `403`。
- `E2E_RELEASE_METADATA_REPO=OWNER/REPO`：验证开启 `ENABLE_RELEASE_METADATA=true` 后的公开只读 Release/Tag 元数据 API（依次校验 `/releases/latest` 的 `HEAD 200` 与 `GET 200` 非空响应、`/tags?per_page=1&page=1` 的 `GET 200` 非空响应、路径穿越标签 `/releases/tags/v1%2F..%2Fv2` 返回 `400`、`/issues` 与带查询参数的 `/releases/latest?extra=1` 返回 `400`）；未设置且未传 `--skip-disabled-checks` 时会检查默认关闭返回 `403`。
- `E2E_RELEASE_METADATA_TAG=TAG`：与 `E2E_RELEASE_METADATA_REPO` 配合使用，验证 `/releases/tags/<TAG>` 返回 `GET 200` 非空响应（支持多段斜杠标签如 `v1/sub/v1.0.0` 与 `%2F` 编码标签如 `v1%2Fsub%2Fv1.0.0`，发请求前按服务端边界校验最多 16 段总路径、512 字节路径上限、单段 255 字节及禁止空段/点穿越）。
- `E2E_LANDING_PAGE=false`（或传入 `--landing-page-disabled`）：默认校验 `GET /` 返回 `200`、`text/plain` 与 `service: gitrelay` / `capabilities:` 标记；当服务端设置了 `ENABLE_LANDING_PAGE=false` 时，设为 `false` 或传入 `--landing-page-disabled` 以改为断言 `GET /` 返回 `400`。

```sh
# 服务端配置 ALLOWED_REPOS / BLOCKED_REPOS 时，覆盖默认仓库并校验策略拦截
E2E_REPO=my-org/allowed-repo \
E2E_LARGE_REPO=my-org/allowed-large-repo \
E2E_BLOCKED_REPO=my-org/blocked-repo \
  ./scripts/verify-e2e.sh https://relay.example.com

# 若白名单仅放行单个公开仓库，可附带 --skip-large 跳过大仓库浅克隆
E2E_REPO=my-org/allowed-repo \
E2E_BLOCKED_REPO=my-org/blocked-repo \
  ./scripts/verify-e2e.sh --skip-large https://relay.example.com

# 服务端同时开启多项可选能力时，一并传入全部已开启能力对应的 E2E_* 变量
E2E_PRIVATE_REPO=OWNER/PRIVATE_REPO \
E2E_PUSH_REPO=OWNER/PUSH_REPO \
E2E_RELEASE_URL=https://github.com/OWNER/REPO/releases/latest/download/SHA256SUMS \
E2E_ARCHIVE_URL=https://github.com/OWNER/REPO/archive/refs/heads/main.tar.gz \
E2E_RAW_URL=https://raw.githubusercontent.com/OWNER/REPO/main/README.md \
E2E_LFS_REPO=OWNER/LFS_REPO \
E2E_RELEASE_METADATA_REPO=OWNER/REPO \
E2E_RELEASE_METADATA_TAG=v1/sub/v1.0.0 \
  ./scripts/verify-e2e.sh https://relay.example.com

# 仅针对多能力中继执行单项校验时，使用 --skip-disabled-checks 跳过其余默认关闭断言
E2E_RELEASE_URL=https://github.com/OWNER/REPO/releases/latest/download/SHA256SUMS \
  ./scripts/verify-e2e.sh --skip-disabled-checks https://relay.example.com
```

常见报错排查（排查某项可选能力返回 `403` 或验证白名单连通性时，也可先执行 `curl -fsS https://relay.example.com/` 核对服务端当前实际开启的能力开关）：

| 现象或状态码 | 原因 | 处理方式 |
|---|---|---|
| `Empty reply from server` 或 HTTP/2 `INTERNAL_ERROR` / reset | 当前机器公网出口 IP 未在反代白名单 | 用 `curl -s https://ifconfig.me` 核对出口 IP，联系服务端加入白名单 |
| `401` 且报 `terminal prompts disabled` | 服务端已开启认证透传，但本地未给 `relay.example.com` 配置 `credential.helper` 或凭据无效 | 按第 3 节配置辅助器，用 `git config --show-origin --get-all credential.https://relay.example.com.helper` 核对首条为空值重置，再用 `printf "protocol=https\nhost=relay.example.com\n\n" \| git credential fill` 自检 |
| 访问私有仓库或 LFS batch 返回 `403`（`authentication passthrough is disabled on this relay`） | 服务端未开启 `ENABLE_AUTH_PASSTHROUGH=true`，上游返回 `401` 后由中继直接以 `403` 拒绝 | 联系服务端开启 `ENABLE_AUTH_PASSTHROUGH=true`，或改用直连访问私有仓库 |
| `git push` 返回 `403`（`git push is disabled on this relay`） | 服务端处于默认只读模式（未开启 `ENABLE_PUSH`） | 如需直推，按第 2 节配置 `pushInsteadOf` 或请服务端开启 `ENABLE_PUSH` |
| 下载公开 Release / Archive / Raw 返回 `403`（`release downloads are disabled on this relay` / `archive downloads are disabled on this relay` / `raw downloads are disabled on this relay`） | 路径格式合法，但服务端未开启对应可选下载开关 | 联系服务端开启 `ENABLE_RELEASE_DOWNLOAD=true`、`ENABLE_ARCHIVE_DOWNLOAD=true` 或 `ENABLE_RAW_DOWNLOAD=true` |
| Git LFS 拉取或推送返回 `403`（`git lfs is disabled on this relay` / `git lfs upload is disabled on this relay`） | 服务端未开启 `ENABLE_LFS=true`，或触发了 LFS 上传（只读 LFS 代理无条件拒绝 `operation: "upload"`，与 `ENABLE_PUSH` 无关） | 联系服务端开启 `ENABLE_LFS=true`；只读中继不支持 LFS 上传，推送请直连上游 |
| 查询 Release/Tag 元数据 API 返回 `403`（`release metadata proxy is disabled on this relay`） | 路径格式合法，但服务端未开启 `ENABLE_RELEASE_METADATA=true` | 联系服务端开启 `ENABLE_RELEASE_METADATA=true` |
| 请求返回 `403`（`repository not allowed`） | 服务端配置了 `ALLOWED_REPOS` / `BLOCKED_REPOS` 仓库访问策略，目标仓库不在允许范围或位于黑名单 | 确认目标仓库是否应被放行，联系服务端调整 `ALLOWED_REPOS` / `BLOCKED_REPOS` 后重启，或改用直连访问 |
| 请求返回 `400`（按当前已开启能力返回针对性提示，如 `missing GitHub path suffix`、`missing or unsupported Git Smart HTTP service query`、`invalid upstream URL scheme`、`disallowed upstream host`、`unsupported GitHub path`） | 仅提供了裸仓库地址（提示会随服务端是否开启下载/LFS 能力变化）、`info/refs` 缺少或传入非法 `service` 参数（提示会随 `ENABLE_PUSH` 变化）、使用了未启用的上游协议/主机、携带非法查询参数，或访问了不支持的 GitHub 路径（如 `/tree/main`） | 按响应正文提示核对目标地址与查询参数，并使用 `git clone` / `curl` 请求当前实例支持的端点（可先 `curl -fsS https://relay.example.com/` 查看路由模板） |
| 请求返回 `405`（`method not allowed` 或 `unsupported HTTP method for ...; allowed: ...`，响应含路由级 `Allow` 头） | 发送了 `CONNECT` 或其他非允许 HTTP 方法（如 `PUT` / `DELETE` / `PATCH`），对未开启的可选下载/元数据路由、`/healthz`、`/metrics` 或 Git Smart HTTP 路径发起了 `HEAD` 探测（在限流与并发槽之前直接返回 `405`），或对已识别路由使用了错误方法（如 `POST /info/refs` 返回 `Allow: GET`、`GET /git-upload-pack` 或 `GET /info/lfs/objects/batch` 返回 `Allow: POST`、`POST` 访问公开下载或元数据路由返回 `Allow: GET` 或 `Allow: GET, HEAD`） | 按响应 `Allow` 头（`GET`、`POST` 或 `GET, HEAD`）调整请求方法；若需对公开下载或 Release/Tag 元数据端点使用 `HEAD`，请先联系服务端开启对应可选开关 |
| 请求返回 `408`（`git request body read timed out` / `git lfs batch request body read timed out`，响应含 `Connection: close`） | Git `POST` 请求体触发 10 秒单次空闲读超时、超过总读取时长上限（`git-upload-pack` 5 分钟 / `git-receive-pack` 15 分钟）或在 20 秒宽限窗口后吞吐低于 1 KiB/s，或 LFS batch 请求体整体读取超过 10 秒总超时（客户端上传停滞或慢速连接超时） | 检查客户端上传网络稳定性与本地代理缓冲配置后重试 |
| 请求返回 `413`（响应体包含当前生效的 MiB 与字节上限） | 请求体超过服务端上限（拉取默认 32 MiB、推送默认 128 MiB、LFS batch 固定 1 MiB） | 拆分提交历史后再推送，或按需由服务端调整 `GIT_REQUEST_MAX_BYTES` / `GIT_PUSH_MAX_BYTES` |
| 请求返回 `429` | 触发全局令牌桶限流或并发槽上限 | 稍等后重试 |
| 请求返回 `502`（`upstream redirect loop` / `upstream redirect limit exceeded` / `unsupported upstream redirect`） | 上游重定向发生自环、下载跳转超过 2 跳上限，或重定向未通过校验（如 `POST` 重定向、跨主机跳转、非法目标） | 用 `git ls-remote` 或 `curl -I` 检查上游真实地址与跳转链，或联系服务端查日志 |
| 请求返回 `502`（`upstream request failed`） | 上游网络连接失败或传输中断 | 稍后重试，或联系服务端查看上游连通性与日志 |
| 请求返回 `504`（`upstream request timed out`） | 上游 GitHub 请求超时 | 稍后重试，或联系服务端检查上游网络延迟与日志 |
