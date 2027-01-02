# 架构设计与核心取舍

本文档以轻量 ADR（Architecture Decision Record）形式记录 `gitrelay` 的关键设计选择。每条记录明确写出结论、取舍原因、接受的代价与重估前提，作为后续功能演进与 AI 协作的长期护栏。

---

## ADR-1 仅做 Git Smart HTTP 中继，不做通用代理与文件镜像

- **决策**：默认仅转发校验通过的 `https://github.com/<owner>/<repo>.git` Git Smart HTTP 端点，明确拒绝 HTTP `CONNECT`、Release 附件、Archive 源码包、Raw 文件、Git LFS、`api.github.com`、`raw.githubusercontent.com` 与网页浏览。默认只放行 `git-upload-pack`。`git-receive-pack` 由 ADR-9 单独打开，不扩大主机白名单；公开 GitHub Release 资产流式下载由 ADR-10 单独打开；公开 GitHub Archive 源码包流式下载由 ADR-11 单独打开；只读 Git LFS 代理（batch 元数据与白名单对象存储流式下载）由 ADR-12 单独打开；公开只读 GitHub Release/Tag 元数据 API 代理（`ENABLE_RELEASE_METADATA`，`api.github.com` 严格白名单路径）由 ADR-13 单独打开；公开 GitHub Raw 文件流式下载（`ENABLE_RAW_DOWNLOAD`，`raw.githubusercontent.com`、`github.com/<owner>/<repo>/raw/...` 与直接改写至 `raw.githubusercontent.com` 的 `github.com/<owner>/<repo>/blob/...`）由 ADR-15 单独打开。
- **原因与取舍**：支持任意下载或 `CONNECT` 会立刻把个人小服务变成开放代理或高带宽大文件镜像，既放大 SSRF、滥用和滥发流量风险，也容易把低配 VPS 带宽和内存打满。把协议面收窄到 Git Smart HTTP，使目标解析、请求体校验和内容类型约束都可以精确白名单化。
- **接受的代价**：公开 Release / Archive / Raw 下载均默认关闭，需要分别显式开启对应开关（见 ADR-10、ADR-11、ADR-15）；且不支持私有仓库 Release / Archive / Raw 资产及通用 GitHub 网页镜像（`/blob/` 仅在 `ENABLE_RAW_DOWNLOAD=true` 时直接改写为 `raw.githubusercontent.com` 原始文件拉取，绝不代理 HTML 页面）。
- **重估条件**：已通过 ADR-12 完成只读 Git LFS 代理的域名白名单、大小上限与凭据隔离设计；若未来需要支持 Git LFS 上传（`PUT` 对象存储）或第三方自建 LFS 服务器，仍需单独评估上传限流、超时与主机边界。

## ADR-2 采用零第三方依赖的 Go 标准库，而非 Rust

- **决策**：使用 Go 标准库实现全部核心功能，保持 `go.mod` 零外部依赖，而不采用 Rust 重写。
- **原因与取舍**：
  - 线上在 2 vCPU、3.6 GiB 内存的 VPS 上实测，Go 版静态二进制约 `6.9 MiB`，常驻内存约 `5 到 7 MiB`；真实仓库克隆耗时中超过 90% 消耗在跨国网络 RTT 与 GitHub 上游响应，本机 CPU 与 GC 耗时几乎可忽略。
  - Go 标准库原生覆盖 HTTP/1.1、HTTP/2、TLS、自定义拨号、`slog` 与 `-race` 检测，后续安全修补只需升级单一 Go 工具链重编；且 `CGO_ENABLED=0` 可在 CI 中秒级产出 `linux/amd64` 与 `linux/arm64` 静态二进制。
  - Rust 标准库不包含异步运行时、HTTP 栈与 TLS，同等能力需引入 `tokio`、`hyper`、`rustls` 等数十到上百个 crate，依赖审计、大版本升级与 musl 静态交叉编译的长期维护成本远高于 Go。
- **接受的代价**：进程常驻内存比 Rust 略高约 `2 到 3 MiB`，且存在亚毫秒级 GC 停顿。
- **重估条件**：当部署目标变为 `64 到 256 MiB` 极低内存嵌入式/路由器设备，或并发规模扩大到数千长连接、出现 CPU 或尾延迟瓶颈时，再评估 Rust。

## ADR-3 无状态流式转发与低配 VPS 资源裁剪

- **决策**：不设本地磁盘缓存，不落盘临时 packfile；使用 `sync.Pool` 复用 32 KiB 缓冲逐块流式转发并立即 `Flush`；上下游 `gzip` 请求与响应原样透传，不在进程内解压。
- **原因与取舍**：低配 VPS 磁盘与内存都有限，磁盘缓存会引入淘汰策略、锁竞争、残缺缓存清理和冷热膨胀等一整套状态复杂度。流式转发配合全局并发槽（默认 `8`）、令牌桶限流（默认 `10 req/s`、突发 `20`）、请求体上限（`git-upload-pack` 默认 `32 MiB`，`git-receive-pack` 默认 `128 MiB`）、Git `POST` 请求体读取保护（通过 `http.ResponseController.SetReadDeadline` 施加默认 `10s` 单次空闲读超时并按总读取时长上限钳位——`git-upload-pack` 默认 `5m`、`git-receive-pack` 默认 `15m`——同时在初始宽限窗口 `20s` 后按 `10s` 窗口强制至少 `1 KiB/s` 最低吞吐；任一超时或慢速滴流触发时返回 `408 Request Timeout`、`Connection: close` 且 `error_kind="request_timeout"` 并释放并发槽，读取完成后重置为 `time.Time{}` 以保留 Keep-Alive 复用）与 `systemd` 内存配额（`GOMEMLIMIT=128MiB`、`MemoryHigh=128M`、`MemoryMax=192M`），可以把最坏情况资源占用锁死在可控区间，同时避免压缩炸弹攻击与慢速/停滞请求体长期占满并发槽。
- **接受的代价**：多个客户端重复克隆同一大仓库时每次都会回源 GitHub，无法复用本地磁盘缓存。
- **重估条件**：当团队级高频重复拉取同一超大仓库、且部署机器具备独立大容量存储与足够内存时，再评估是否单独引入外部缓存层。

## ADR-4 强制回环监听，公网访问控制收口到宿主机反代

- **决策**：`gitrelay` 强制校验 `LISTEN_ADDR` 必须为回环地址（`127.0.0.1`、`::1` 或 `localhost`），删除进程内 Basic Auth；TLS 终止、固定源 IP 白名单（或 mTLS）以及屏蔽公网 `/healthz` 和 `/metrics` 全部交由宿主机 Caddy 或 Nginx 处理。
- **原因与取舍**：将认证与网络隔离放在前置反代，一方面复用宿主机现成的 80/443 证书自动续期与连接终止能力，另一方面把非白名单流量挡在进入 Go 进程之前（Caddy `handle { abort }` 或 Nginx `return 444` 直接断开），减少应用层攻击面与重复配置。强制回环校验则从代码层面防止误配导致服务裸奔公网。
- **接受的代价**：无法脱离反向代理直接向公网提供 HTTPS 服务。
- **重估条件**：若未来需要在无反代的纯独立环境中直接暴露公网端口，需重新设计内置 TLS 与认证模块后再放开监听校验。

## ADR-5 零服务端凭据原则与标准 HTTP 认证透传

- **决策**：服务端绝不保存或配置常驻 GitHub PAT。私密仓库读取和可选 `git push` 共用默认关闭的环境变量 `ENABLE_AUTH_PASSTHROUGH`（默认 `false`）。默认关闭时，进程剥离客户端 `Authorization` 请求头与上游 `WWW-Authenticate` 响应头，并在 Git Smart HTTP 或 Git LFS batch 收到上游 `401 Unauthorized` 时丢弃至多 4 KiB 响应体、直接返回 `403 Forbidden`（`authentication passthrough is disabled on this relay`，LFS batch 为 `application/vnd.git-lfs+json`）且在结构化日志中记录 `error_kind="feature_disabled"`（公开 Release/Archive/Raw 下载、LFS 对象存储下载与公开 Release/Tag 元数据 API 本就始终剥离凭据，不改写其上游 `401`）。开启后，进程仅在目标通过校验且指向 `https://github.com`（Git Smart HTTP / LFS batch）时透传客户端 `Authorization` 请求头，且仅在上游返回 `401 Unauthorized` 时原样透传 `WWW-Authenticate` 响应头以触发本地凭据协商，同时配合宿主机 Caddy `format filter` 删除日志中的 `Authorization`、`Cookie`、`Proxy-Authorization` 与 `Set-Cookie` 字段。`ENABLE_PUSH=true` 在启动时要求 `ENABLE_AUTH_PASSTHROUGH=true`。推送不另建凭据通道，见 ADR-9。明确拒绝以下四种替代凭据注入方案：
  - **服务端常驻 PAT（环境变量或密钥文件）**：一旦 VPS 或白名单内任意客户端失陷，攻击者即可获取该 PAT 覆盖的全部仓库权限，违背按客户端最小权限隔离原则。
  - **自定义非标准 HTTP 请求头（如 `X-GitHub-Token`、`X-Relay-Token`）**：破坏标准 Git Smart HTTP `401` 协商流程，绕过反向代理和日志组件的默认敏感头脱敏规则，并迫使服务端解析和改写凭据。
  - **目标 GitHub URL 内嵌凭据（`/https://user:PAT@github.com/...`）**：`target.go` 在 `u.User != nil` 时直接以 `400` 拒绝，防止密钥进入请求路径后残留在反向代理日志、报错输出和终端历史中。
  - **路径前缀携带 Token（`/<TOKEN>/https://github.com/...`）**：将密钥暴露在 URL 路径中，带来日志、监控链路和 shell 历史泄漏风险，同时破坏直接拼接中继域名的标准 Git URL 形式。
- **原因与取舍**：标准 `Authorization` 与 `WWW-Authenticate` 按需透传让 `gitrelay` 保持无状态纯转发，不解析凭据内容，也不落盘任何密钥。虽要求每台客户端机器按中继域名配置本地 `credential.helper`，但换来了服务端零密钥落盘、按客户端最小权限隔离以及全链路日志零凭据泄漏。
- **接受的代价**：客户端访问私密仓库或通过中继 `git push` 时，需要在本地为中继域名配置 Git 凭据辅助器，无法实现免客户端鉴权的全局代拉或代推。
- **重估条件**：仅在封闭私网内作为受控 CI 专用只读拉取代理、且明确接受机器级凭据托管风险时，才考虑独立派生模式。

## ADR-6 原生 systemd 静态二进制部署，不引入 Docker

- **决策**：采用单个静态编译二进制配合加固后的 `systemd` 单元和宿主机反代部署，通过 GitHub Release 产物与 `SHA256SUMS` 校验完成原子替换升级，不维护 Docker Compose 方案。`gitrelay check-config` 与服务启动在遇到配置错误（`*configError`）时统一返回 `78`（`EX_CONFIG`），运行/IO/健康检查错误保持 `1`，CLI 参数错误保持 `2`；`deploy/gitrelay.service` 通过 `RestartPreventExitStatus=78` 让 `ExecStart` 在配置非法并记录结构化错误日志后直接进入 `failed` 状态，避免 `RestartSec=3s` 重试循环（不使用 `ExecStartPre`，以免污染 JSON 日志或阻断回滚至旧版二进制）；`scripts/ops.sh` 在 `status`、`check-config`、`feature`、`policy`、`upgrade` 与 `rollback` 中于替换线上文件或重启服务前统一执行预检。
- **原因与取舍**：低配 VPS 通常未预装 Docker，引入容器引擎会常驻额外内存与磁盘开销，并增加宿主机端口与网络命名空间排查复杂度。Go 静态二进制天然无运行时依赖，配合 `DynamicUser=yes`、`ProtectSystem=strict`、`PrivateTmp=yes`、`NoNewPrivileges=yes` 与 cgroup 资源上限即可获得清晰隔离。
- **接受的代价**：多机规模化编排不如容器镜像统一，需要依赖宿主机 `systemd`。
- **重估条件**：如果未来部署目标转向 Kubernetes 或多节点容器平台，再按需补充极简 scratch/distroless 镜像构建流程。

## ADR-7 O(1) 轻量观测，不引入外部监控栈

- **决策**：请求日志以单行 JSON 输出到标准输出并交由 `systemd-journald` 收集与轮转，严禁记录原始 URL、查询参数与请求头；回环 `/metrics` 仅暴露固定 `atomic.Int64` 标量，不带仓库名、IP 或路径等动态标签。
- **原因与取舍**：低配 VPS 不适合常驻 Prometheus、Grafana 或日志采集代理。固定标量指标保证了无论运行多久、访问多少仓库，进程内存占用都保持 O(1)；`journald` 配合 `LogRateLimit` 与 `SystemMaxUse` 即可防止异常流量写满磁盘。
- **接受的代价**：无法直接按单个仓库维度聚合历史流量曲线，只能从近期日志按需过滤统计。
- **重估条件**：当服务转为多人共享并需要按仓库或用户做长期计费/审计报表时，再接入外部时序与日志存储。

## ADR-8 只改写校验过的 info/refs 重定向

- **决策**：`CheckRedirect` 返回 `http.ErrUseLastResponse`。`parseRedirectTarget` 决定能否把这次重定向交回客户端。只接受当前请求是 `GET /info/refs?service=git-upload-pack`，状态码是 `301`、`302`、`307` 或 `308`，且响应里只有一个 `Location`。`Location` 必须是 `https://github.com/...`，或以单个 `/` 开头的源站相对路径。相对路径通过拼接 `https://github.com` 还原，不调用 `url.ResolveReference`，路径里的 `..` 保持原样并在校验时拒绝。还原后的地址走与客户端请求相同的只读路径校验。通过后，服务用相同状态码返回根相对 `Location`，值为 `/https://github.com/<owner>/<repo>.git/info/refs?service=git-upload-pack`，并丢弃上游响应体最多 4 KiB。响应保留 `X-Content-Type-Options`、`Content-Security-Policy`、`Referrer-Policy`，以及值为 `private, no-store` 的 `Cache-Control`。不转发 `Set-Cookie` 和 `WWW-Authenticate`。自环、跨主机、`http`、用户信息、显式端口、片段、额外查询参数、`POST`、多值 `Location` 和其他 `3xx` 都返回 `502`。`error_kind` 为 `upstream_redirect`，自环为 `upstream_redirect_loop`。日志和错误正文都不包含 `Location` 或 `Authorization`。
- **原因与取舍**：仓库改名或转移后，GitHub 在 `info/refs` 上返回重定向。若在服务端跟随，后续 `POST /git-upload-pack` 必须先缓存请求体才能重放。上限是 `GIT_REQUEST_MAX_BYTES`，默认 32 MiB，最大 1 GiB。这会打破 32 KiB 流式转发，也会超出 `MemoryMax=192M`。把校验后的 `Location` 交回 `git` 后，客户端打印 `warning: redirecting to ...`，并把后续 `POST` 直接发到新仓库。规范化后的 URL 与当前 `info/refs` 相同时立即返回 `502`。两个仓库互相把 `info/refs` 指到对方时，由 `git` 最多跟随 20 次重定向和现有令牌桶的 `429` 终止。进程不保存跳转链，也不把 `Authorization` 发到其他主机。
- **接受的代价**：`git` 会显示重定向警告，远程 URL 变为中继上的新仓库路径。`POST` 上的 `3xx` 直接返回 `502`，服务端不重放请求体。Git 2.35 在 `401` 早于 `301` 时不会更新仓库基址。私有仓库要先在旧路径返回重定向，再在新路径返回 `401`。
- **重估条件**：如果 GitHub 改为只在 `POST /git-upload-pack` 上重定向，或必须隐藏客户端的重定向警告，再评估有上限的请求体缓冲。在此之前不在服务端跟随重定向。

## ADR-9 可选打开 git push 且重定向保持只读

- **决策**：默认拒绝 `git-receive-pack`（结构合法的 `GET /info/refs?service=git-receive-pack` 与 `POST /git-receive-pack` 返回 `403 Forbidden`、`git push is disabled on this relay` 且日志记录 `error_kind="feature_disabled"`，与非法路径的 `400` 区分）。只有 `ENABLE_PUSH=true` 且 `ENABLE_AUTH_PASSTHROUGH=true` 时，才放行 `GET /info/refs?service=git-receive-pack` 和 `POST /git-receive-pack`。`GIT_PUSH_MAX_BYTES` 单独限制推送请求体，默认 `134217728` 字节（128 MiB），最大 1 GiB。变量只要出现就校验，与推送开关是否打开无关。已知 `Content-Length` 超限时，在拨号前返回 `413`。长度未知时，用 `http.MaxBytesReader` 按同一上限流式截断并返回 `413`。`Content-Type` 必须是 `application/x-git-receive-pack-request`。`Content-Encoding` 只允许空值或大小写不敏感的 `gzip`，压缩字节原样转发，进程内不解码。`parseRedirectTarget` 只接受 `GET /info/refs?service=git-upload-pack`，并用 `allowPush=false` 校验 `Location`。`git-receive-pack` 上的任何 `3xx` 返回 `502`，`error_kind` 为 `upstream_redirect`。
- **原因与取舍**：GitHub 拒绝每一次未认证的 push。只打开 `ENABLE_PUSH` 而继续剥离 `Authorization` 时，客户端会在 `401` 上反复重试。启动时拒绝这种组合，操作者必须先完成 Caddy 脱敏。推送包通常大于 `git-upload-pack` 请求，所以上限与 `GIT_REQUEST_MAX_BYTES`（默认 32 MiB）分开，但仍不超过 1 GiB，避免一个请求长时间占住并发槽和带宽。服务端跟随 `POST` 重定向必须先缓冲请求体。推送沿用 ADR-8，不缓冲，也不把只读 `info/refs` 重定向改写到 `git-receive-pack`。
- **接受的代价**：默认部署不能 `git push`。开启后，客户端 PAT 需要对目标仓库具备 `Contents: Read and write`。服务端不保存该 PAT。超限推送直接失败，不落盘。`git-receive-pack` 的重定向不能改写成中继路径。
- **重估条件**：如果需要匿名推送、服务端托管 PAT，或在 `POST /git-receive-pack` 上跟随重定向，先单独重做凭据存储和请求体缓冲。

## ADR-10 可选开启公开 GitHub Release 资产流式下载加速

- **决策**：默认拒绝所有 GitHub Release 路径（结构合法的 `GET` 公开 Release 下载路径返回 `403 Forbidden`、`release downloads are disabled on this relay` 且日志记录 `error_kind="feature_disabled"`，畸形或带查询参数路径仍返回 `400`，未开启时的 `HEAD` 仍在限流前返回 `405`）。仅当显式开启 `ENABLE_RELEASE_DOWNLOAD=true`（默认 `false`）时，放行 `GET` 与 `HEAD` 的 `/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>` 与 `/https://github.com/<owner>/<repo>/releases/latest/download/<asset>`（其中 `/releases/download/<tag>/<asset>` 支持含 `/` 的多段标签，`<tag>` 内允许 `%2F`/`%2f` 并规范化为 `/`，同时限制展开后路径总段数不超过 16 段且规范化路径总长不超过 512 字节，`/releases/latest/download/<asset>` 仍严格限定为 6 段；拒绝 `.git` 仓库后缀、查询参数、`<asset>` 中的 `%2F`/`%2f`、多重编码、`..`、`.`、空段、控制字符、百分号编码穿越及 `POST`）。开启后顶层方法白名单扩展为 `GET, HEAD, POST`（未开启时保持 `GET, POST`），但 `/healthz`、`/metrics` 与所有 Git Smart HTTP 路径仍拒绝 `HEAD`。仅在该路径上由服务端循环跟随最多 2 跳 `301`/`302`/`307`/`308` 重定向：每跳单值 `Location` 经 `parseDownloadRedirectTarget` 校验，仅允许 `https`、无用户信息、无显式端口、无片段，且主机属于 `{github.com, release-assets.githubusercontent.com, objects.githubusercontent.com}`（其中跳向 `github.com` 时必须仍满足 Release 下载路径白名单且无查询参数，跳向对象存储主机时保留签名查询参数并拒绝 `.`/`..`/空段）；每一跳均经过 `guardedDial` 公网 IP 固定拨号（关闭开关时拨号器仍仅允许 `github.com:443`）。Release 路径严格遵循零凭据原则，无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启，首跳与后续跳均绝不发送 `Authorization` 或 `Cookie`，且不转发上游 `WWW-Authenticate` 与 `Set-Cookie`。流式透传使用现有 32 KiB `sync.Pool` 缓冲、零磁盘缓存，透传 `Range`/`If-Range`/`If-None-Match`/`If-Modified-Since` 请求头及 `Accept-Ranges`/`Content-Range`/`Content-Disposition`/`ETag`/`Last-Modified` 响应头，直接透传无 `Location` 头的 `304 Not Modified` 条件缓存响应，`HEAD` 响应在写出头后直接返回。并发与限流沿用现有 `MAX_CONCURRENT` 与全局令牌桶，不额外引入配置项。日志仅记录 `action="release_download"` 与 `repo`，严禁输出 `<tag>`、`<asset>`、`Location` 或签名查询参数；`/metrics` 新增固定标量 `gitrelay_release_downloads_total`。
- **原因与取舍**：在无本地代理客户端、仅靠白名单使用 `gitrelay` 的服务器与容器环境中，`curl` 下载公开 Release 二进制资产是仅次于 `git clone/fetch` 的高频需求。由于 `github.com` 会 `302` 跳转到 `release-assets.githubusercontent.com` 或 `objects.githubusercontent.com`，透传 `302` 无法加速受限网络客户端，因此需要有界（最多 2 跳，覆盖 `latest -> tag -> 对象存储`）且主机白名单锁定的服务端流式跟随。保持单个 `ENABLE_RELEASE_DOWNLOAD` 开关、默认关闭与拨号白名单按开关收敛，使默认部署的攻击面零变化；限制仅公开资产并彻底剥离凭据，避免了跨主机凭据泄漏与 `api.github.com` 复杂度。
- **接受的代价**：不支持私有仓库 Release 资产下载（不接入 `api.github.com`）；超过 2 跳的重定向（如改名仓库叠加 `latest`）直接返回 `502`；下载流量与 Git Smart HTTP 共享全局 `MAX_CONCURRENT` 槽位。
- **重估条件**：若多人共用场景下大文件下载持续挤占 Git 并发槽，再评估独立并发子配额；若确需私有 Release 下载，需单独设计 `api.github.com` 凭据隔离边界。

## ADR-11 可选开启公开 GitHub Archive 源码包流式下载加速

- **决策**：默认拒绝所有 GitHub Archive 路径（结构合法的 `GET` 公开 Archive 下载路径返回 `403 Forbidden`、`archive downloads are disabled on this relay` 且日志记录 `error_kind="feature_disabled"`，畸形或带查询参数路径仍返回 `400`，未开启时的 `HEAD` 仍在限流前返回 `405`）。仅当显式开启 `ENABLE_ARCHIVE_DOWNLOAD=true`（默认 `false`，独立于 `ENABLE_RELEASE_DOWNLOAD` 与 `ENABLE_AUTH_PASSTHROUGH`）时，放行 `GET` 与 `HEAD` 的 `/https://github.com/<owner>/<repo>/archive/...`（后缀仅限 `.tar.gz` 与 `.zip`，拒绝查询参数、`.git` 仓库后缀、空段、`.`、`..`、控制字符、编码分隔符与多重编码穿越，并限制最多 16 段且路径总长不超过 512 字节）；不直接向客户端开放裸 `codeload.github.com` 入口。开启 `ENABLE_RELEASE_DOWNLOAD` 或 `ENABLE_ARCHIVE_DOWNLOAD` 任一开关时，顶层方法白名单扩展为 `GET, HEAD, POST`，但仅对应已开启的公开下载路由放行 `HEAD` 进入路径校验，其余所有路径的 `HEAD` 均在限流和并发槽之前直接返回 `405`。Archive 路径复用服务端最多 2 跳 `301`/`302`/`307`/`308` 循环跟随，但重定向主机白名单与 Release 严格隔离，仅允许 `{github.com, codeload.github.com}`（跳向 `github.com` 时必须仍满足 Archive 路径白名单且无查询参数，跳向 `codeload.github.com` 时要求无查询参数且经反复解码无路径穿越）；拨号器仅在 `ENABLE_ARCHIVE_DOWNLOAD=true` 时额外允许 `codeload.github.com:443`，每跳均走 `guardedDial` 公网 IP 固定拨号。严格零凭据透传（绝不发送 `Authorization` 或 `Cookie`，不转发 `WWW-Authenticate` 或 `Set-Cookie`），透传 `If-None-Match`/`If-Modified-Since` 请求头、`ETag`/`Last-Modified` 响应头及无 `Location` 头的 `304 Not Modified` 条件缓存响应，复用 32 KiB `sync.Pool` 零落盘流式转发（兼容 `codeload.github.com` 无 `Content-Length` 动态打包流）。日志仅记录 `action="archive_download"` 与 `repo`；`/metrics` 新增固定标量 `gitrelay_archive_downloads_total`。
- **原因与取舍**：CMake FetchContent、Bazel、Homebrew 与容器构建脚本高频拉取 `/archive/refs/tags/<tag>.tar.gz`、`/archive/refs/heads/<branch>.tar.gz` 与 `/archive/<sha>.tar.gz`，其 1 跳 `302` 指向 `codeload.github.com`。与 `ENABLE_RELEASE_DOWNLOAD` 拆分为独立开关并隔离各自重定向/拨号白名单，确保最小权限与默认零攻击面变化。
- **接受的代价**：不支持私有仓库 Archive 下载；`codeload.github.com` 实时打包无 `Content-Length` 且不支持 `Range` 断点续传；超大仓库实时打包首包耗时受现有 `ResponseHeaderTimeout`（60s）约束，下载期间共享全局 `MAX_CONCURRENT` 槽位。
- **重估条件**：若高频拉取超大仓库 Archive 导致 `codeload` 首包超时或挤占 Git 槽位，再评估独立并发子槽或超时配置。

## ADR-12 可选开启只读 Git LFS 代理（batch 改写与白名单对象流式下载）

- **决策**：默认关闭 `ENABLE_LFS=false`，此时对结构合法的 `POST /https://github.com/<owner>/<repo>[.git]/info/lfs/objects/batch`（无查询参数）返回 `403 Forbidden`（`error_kind="feature_disabled"`），且 `isAllowedDialHost` 与默认部署完全一致、不放行任何 LFS 对象存储主机。仅当显式开启 `ENABLE_LFS=true` 时：
  - 放行 `POST /<owner>/<repo>[.git]/info/lfs/objects/batch`（空查询字符串），使用 Go 标准库 `mime.ParseMediaType` 校验 `Content-Type` 为 `application/vnd.git-lfs+json`，拒绝携带 `Content-Encoding` 的压缩请求体，并以 `http.MaxBytesReader` 将 batch 请求体严格限制在 `1 MiB`；读取 batch 请求体前通过独立于上游 `MAX_CONCURRENT` 槽位的专用读取信号量（容量 `min(MAX_CONCURRENT, 16)`）限制并发缓冲数量，满载时立即返回 `429 Too Many Requests`（`application/vnd.git-lfs+json`、`Retry-After: 1`、`error_kind="concurrency_limited"`，计入 `gitrelay_rejected_concurrency_total`），防止大量并发慢速客户端在获取上游槽位前耗尽 `GOMEMLIMIT=128MiB` / `MemoryMax=192M` 内存预算；读取期间通过 `http.ResponseController.SetReadDeadline` 施加 `10s` 读取超时（完成后重置为 `time.Time{}` 以保留 HTTP/1.1 Keep-Alive `IdleTimeout`），超时返回 `408 Request Timeout`（`error_kind="request_timeout"`），解析校验完成或任一错误退出时立即释放读取信号量，且全局 `MAX_CONCURRENT` 并发槽位仍延后至请求体校验完成、准备发起上游请求前获取，防止慢速或停滞的客户端请求体占满上游并发槽位。
  - 使用 Go 标准库 `encoding/json` 令牌流严格解析有界请求体：要求顶层为单个 JSON 对象且无尾随令牌，拒绝重复顶层键、大小写变体及转义形式（如 `Operation`、`\u006fperation`）；若任意 `operation` 键（含大小写变体/转义）值为 `"upload"` 则无条件返回 `403 Forbidden`（`error_kind="feature_disabled"`，即使开启 `ENABLE_PUSH=true` 也不转发）；仅放行单个精确键 `"operation": "download"` 并将校验后的请求体经规范化重新序列化后再转发上游，杜绝与上游 JSON 解析器的语义差异；拒绝未知、重复、畸形或缺失的 `operation`（`400`）。本阶段只覆盖只读 LFS 拉取，不包含对象存储 `PUT` 上传代理。
  - 向上游 `https://github.com` 发起 batch 请求时固定发送 `Accept-Encoding: identity` 以避免进程内解压（遵守 ADR-3）。仅对 HTTP `200` 的未压缩响应按 `4 MiB` 硬上限缓冲并解析 JSON，若任意对象的 `actions` 包含除 `"download"` 外的键（如 `"upload"` 或 `"verify"`）则直接以 `502 Bad Gateway` 失败关闭；保留其他合法字段的同时，将每个 `objects[].actions.download.href` 的上游 `https` 协议与白名单存储主机大小写无关地校验并规范化为小写后，改写为 `<scheme>://<request-host>/https://<storage-host>/<path>?<query>`：仅当请求为明文回环（`r.Host` 为回环主机、`r.TLS == nil` 且首个非空 `X-Forwarded-Proto` 值不为 `https`）时使用 `http://`，其余场景（所有非回环主机、TLS 请求或经反代 `X-Forwarded-Proto: https` 转发的请求）均默认保持 `https://`。任一 `href` 若非 `https`、含用户信息/片段/显式端口、未通过 `hasSafeAssetPath` 路径安全检查，或主机不在白名单 `{objects.githubusercontent.com, github-cloud.githubusercontent.com, github-cloud.s3.amazonaws.com, media.githubusercontent.com}` 内，均直接以 `502 Bad Gateway` 失败关闭，绝不拨号非法主机。
  - 放行 `GET /https://<lfs-storage-host>/<path>?<query>` 到上述四个白名单存储主机（端口固定 `443`，经 `guardedDial` 公网 IP 固定拨号防 SSRF 与 DNS rebinding），复用 32 KiB `copyBufPool` 零落盘流式转发，支持 `Range`/`If-Range` 断点续传与基于 `If-None-Match`/`If-Modified-Since`（透传 `ETag`/`Last-Modified` 及无 `Location` 头的 `304 Not Modified`）的条件缓存，并与 Git Smart HTTP 共享全局 `MAX_CONCURRENT` 与令牌桶限流。
  - 凭据严格隔离（遵守 ADR-5）：`actionLFSBatch` 仅在 `ENABLE_AUTH_PASSTHROUGH=true` 且目标主机为 `https://github.com` 时透传客户端 `Authorization` 与上游 `401` `WWW-Authenticate`；`actionLFSObjectDownload` 无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启，均绝不向上游发送 `Authorization` 或 `Cookie`，也不向下游转发 `WWW-Authenticate` 或 `Set-Cookie`。
  - 观测保持 O(1) 与零泄漏（遵守 ADR-7）：`/metrics` 新增固定 `atomic.Int64` 标量 `gitrelay_lfs_batch_total` 与 `gitrelay_lfs_downloads_total`；结构化日志仅记录 `action`（`lfs_batch` / `lfs_download`）与 `repo`（batch 请求），绝不记录对象路径、改写前后的 `href` 或预签名查询参数。
- **原因与取舍**：在受限网络下，仅转发 `/info/lfs/objects/batch` 而不改写 `actions.download.href` 时，客户端仍会直连被阻断的对象存储域名导致 `git clone` 失败。通过白名单校验与中继 URL 改写，让 GitHub 签发的预签名对象下载也走 `gitrelay` 的公网 IP 固定拨号与流式转发，同时借助 `1 MiB` 请求、`4 MiB` batch 响应硬上限和 32 KiB 固定缓冲池，使进程内存仍稳妥落在 `GOMEMLIMIT=128MiB` 与 `MemoryMax=192M` 预算内。
- **接受的代价**：只读阶段不支持 LFS 对象上传（`PUT` 存储域名仍被 `405` 拒绝）与非 GitHub 第三方 LFS 服务器；超大单次 batch 响应超过 `4 MiB` 时直接返回 `502`；LFS 大对象下载与 Git Smart HTTP 共享全局并发槽位。
- **重估条件**：若后续需要完整的 `git lfs push` 代理，需单独设计对象上传流式校验、`PUT` 方法按路径隔离、超时与单对象大小上限。

## ADR-13 可选开启公开只读 GitHub Release 与 Tag 元数据 API 代理

- **决策**：默认关闭 `ENABLE_RELEASE_METADATA=false`。关闭时，对结构合法的 `GET` `api.github.com` Release/Tag 元数据路径返回 `403 Forbidden`（`release metadata proxy is disabled on this relay`）并记录 `error_kind="feature_disabled"`，对不支持的 `api.github.com` 路径或查询参数返回 `400 Bad Request`（`error_kind="invalid_target"`），且 `isAllowedDialHost` 与默认部署完全一致、继续阻断 `api.github.com:443`。仅当显式开启 `ENABLE_RELEASE_METADATA=true` 时：
  - **路径与方法白名单**：支持 `/https://api.github.com/...`、`/https:/api.github.com/...` 与 `/api.github.com/...` 前缀；仅允许无请求体的 `GET` 与 `HEAD` 请求访问 `https://api.github.com/repos/<owner>/<repo>` 下的五个只读端点：`/releases`、`/releases/latest`、`/releases/tags/<tag>`、`/releases/<id>`（严格正整数 ID）与 `/tags`。其中 `/releases/tags/<tag>` 与 ADR-10 保持一致，支持含 `/` 的多段标签以及标签内的 `%2F`/`%2f` 并规范化为 `/`，同时限制展开后路径总段数不超过 16 段且规范化路径总长不超过 512 字节；其余所有路径段继续拒绝编码分隔符，全部路径拒绝 `.git` 仓库后缀、`.`/`..`/空段、双重编码穿越、控制字符及写方法（`POST`/`PUT`/`PATCH`/`DELETE`）；仅在 `/releases` 与 `/tags` 上允许正整数 `per_page` 与 `page` 查询参数，拒绝重复或未知查询键。开启后顶层方法白名单扩展为 `GET, HEAD, POST`，但仅对已开启路由放行 `HEAD`，`/healthz`、`/metrics` 与 Git Smart HTTP 路径仍拒绝 `HEAD`。
  - **拨号与主机隔离**：`isAllowedDialHost` 与 `guardedDial` 仅在 `ENABLE_RELEASE_METADATA=true` 时额外放行 `api.github.com:443`，仍经公网 IP 固定拨号防 SSRF 与 DNS rebinding。
  - **零凭据隔离边界（遵守 ADR-5）**：请求头仅白名单透传 `Accept`、`Accept-Encoding`、`If-None-Match`、`If-Modified-Since` 与 `X-GitHub-Api-Version`；与公开 Release/Archive 下载及 LFS 对象存储一致，无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启，均严格剥离 `Authorization`、`Cookie`、`WWW-Authenticate` 与 `Set-Cookie`（且不改写上游 `401`），使客户端 PAT 严格收敛在 `https://github.com`。响应头仅白名单转发 `Content-Type`、`Content-Length`、`Content-Encoding`、`ETag`、`Last-Modified`、`X-RateLimit-Limit`、`X-RateLimit-Remaining`、`X-RateLimit-Reset`、`Retry-After` 与 `Link`（其中 `Link` 原样透传、不改写其中 URL，与下方 JSON `browser_download_url` 不改写策略一致）。
  - **零重定向跟随与 4 MiB 流式上限**：任何来自 `api.github.com` 的 `3xx` 重定向（除无 `Location` 头的 `304 Not Modified` 条件响应外）均直接返回 `502 Bad Gateway`（`error_kind="upstream_redirect"`），确保流量绝不跳转至其他主机。响应体复用现有 32 KiB `copyBufPool` 零落盘流式转发，不对 JSON 正文做改写，并施加 `4 MiB` 硬响应体上限（已知 `Content-Length` 超限在写响应头前返回 `502`，流式分块超限时记为 `error_kind="release_metadata_too_large"` 并中止响应且计入 `upstream_errors`）。
  - **O(1) 轻量观测（遵守 ADR-7）**：`/metrics` 新增固定标量 `gitrelay_release_metadata_requests_total`；结构化日志仅记录 `action="release_metadata"` 与 `repo`，严禁输出原始路径、`<tag>`、查询参数或请求头。
- **原因与取舍**：受限网络环境下的自动安装脚本与 CLI 更新器常需查询 `/repos/<owner>/<repo>/releases/latest` 或 `/tags` 以发现最新版本号与资产文件名，再结合 `ENABLE_RELEASE_DOWNLOAD` 或 `ENABLE_ARCHIVE_DOWNLOAD` 拉取实际文件。以能力粒度命名（`ENABLE_RELEASE_METADATA` 而非泛化的域名开关）可避免未来扩展其他 `api.github.com` 路径时静默扩大旧开关的放行面；同时与公开 Release/Archive 下载保持一致的纯公开零凭据策略，客户端可通过已透传的 `ETag` / `If-None-Match`（`304 Not Modified`）缓解 `api.github.com` 未认证每小时 60 次的配额限制。
- **接受的代价**：不支持私有仓库元数据查询，所有白名单客户端共享 VPS 单出口 IP 的匿名 API 限额（60 次/小时）；不代理 GraphQL、`/users/*`、`/issues` 等其他 GitHub API 路径或写操作；不改写 JSON 响应中的 `browser_download_url`（由客户端自行拼接中继前缀）；超过 `4 MiB` 的超大响应会被直接拒绝。
- **重估条件**：若未来确需为 `api.github.com` 接入其他明确只读路径或认证配额提升方案，需按相同最小权限粒度单独新增开关并重新评估凭据隔离边界。

## ADR-14 在根路径 `GET /` 提供纯文本能力与路由说明页

- **决策**：新增环境变量 `ENABLE_LANDING_PAGE`（默认 `true`，启动日志输出 `landing_page_enabled`）。开启时，对空查询字符串（`r.URL.RawQuery == "" && !r.URL.ForceQuery`）且无请求体的 `GET /` 返回 HTTP `200 OK`、`Content-Type: text/plain; charset=utf-8` 的预渲染纯文本能力与路由说明页；关闭（`ENABLE_LANDING_PAGE=false`）或携带查询参数（如 `/?q=...`、`/?`）以及 `POST /` 仍交由 `parseTarget` 返回 `400 invalid upstream URL`（零查询回显、零重定向），`HEAD /` 继续在限流前返回 `405`。响应沿用全局安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Referrer-Policy: no-referrer`、`Cache-Control: private, no-store`），不输出 HTML/CSS/JS 或请求 `Host`。`GET /` 在 `checkMethod` 与 `h.allow()` 令牌桶限流之后处理，但不占用上游并发槽 `MAX_CONCURRENT`（零上游 I/O）；若携带意外请求体（`r.ContentLength > 0 || len(r.TransferEncoding) > 0`），与其他 `GET` 路由一致返回 `400`（`error_kind="unexpected_body"`）。页面内容在进程启动时按生效配置动态生成结构化 `key: value` 纯文本：`routes:` 与 `examples:` 统一采用 `https://relay.example.com/...` 及小写尖括号占位符（如 `<owner>`、`<repo>`、`<tag>`、`<asset>`、`<ref>`、`<path>`）；`examples:` 始终保留 `git_clone` 与 `git_instead_of`，仅在 `ENABLE_PUSH=false` 时额外输出 `git_push_instead_of`，并仅在开启对应的公开下载或元数据开关（`ENABLE_RELEASE_DOWNLOAD`、`ENABLE_ARCHIVE_DOWNLOAD`、`ENABLE_RAW_DOWNLOAD`、`ENABLE_RELEASE_METADATA`）时按能力输出对应的 `curl` 示例；`unsupported:` 按生效配置动态生成未开启能力与限制说明（涵盖未开启的私有仓库认证透传、`git push`、公开 Release/Archive/Raw 下载、Git LFS 与 `api.github.com`，仅在至少开启一项公开下载或元数据能力时按已开启项列出私有仓库限制，并在配置 `ALLOWED_REPOS` 或 `BLOCKED_REPOS` 时提示被策略拒绝的仓库将返回 `403 repository not allowed` 而不泄露任何具体规则），避免与运行期配置或客户端文档发生漂移。
- **原因与取舍**：白名单客户端或自动化 Agent 首次访问根路径时，原本只能收到 `400 invalid upstream URL`，无法一次请求得知中继当前开启的能力与可用路由格式。采用零依赖、预渲染纯文本而非 HTML 页面，既满足 Agent 与人类可读性，又维持严格 CSP 沙箱与极低内存开销；跳过 `h.slots` 避免本地纯内存响应与上游网络请求互相挤占并发配额。
- **接受的代价**：根路径仅提供纯文本说明，不提供交互式网页表单或动态输入拼接；若希望保持历史 `400` 行为，需显式设置 `ENABLE_LANDING_PAGE=false`。
- **重估条件**：若未来需要在独立管理面板中提供交互式配置能力，应与无状态转发进程解耦并单独设计鉴权边界，不在 `gitrelay` 内引入 HTML 渲染或前端资源。

## ADR-15 可选开启公开 GitHub Raw 文件流式下载加速

- **决策**：默认关闭 `ENABLE_RAW_DOWNLOAD=false`（独立于 `ENABLE_RELEASE_DOWNLOAD`、`ENABLE_ARCHIVE_DOWNLOAD`、`ENABLE_LFS`、`ENABLE_RELEASE_METADATA` 与 `ENABLE_AUTH_PASSTHROUGH`）。关闭时，对结构合法的 `raw.githubusercontent.com`、`github.com/<owner>/<repo>/raw/...` 与 `github.com/<owner>/<repo>/blob/...` 的 `GET` 请求返回 `403 Forbidden`（`raw downloads are disabled on this relay`）并记录 `error_kind="feature_disabled"`，对非法路径或携带查询参数的请求返回 `400 Bad Request`（`error_kind="invalid_target"`），`HEAD` 请求仍在限流和并发槽之前返回 `405 Method Not Allowed`，且 `guardedDial` 继续阻断 `raw.githubusercontent.com:443`，保持默认部署的主机白名单、方法白名单与攻击面零变化。仅当显式开启 `ENABLE_RAW_DOWNLOAD=true` 时：
  - **路径与方法白名单**：放行无查询字符串、无请求体的 `GET` 与 `HEAD` 请求访问三种公开 Raw URL 形式：`https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path...>`（至少 4 段）、`https://github.com/<owner>/<repo>/raw/<ref>/<path...>`（至少 5 段）与 `https://github.com/<owner>/<repo>/blob/<ref>/<path...>`（至少 5 段，直接改写为 `https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path...>` 以跳过一次上游跳转且零 HTML 代理），兼容 `/https://...`、`/https:/...` 与裸主机前缀。全部路径段均经 `decodePathSegment` 校验，拒绝 `<repo>` 带 `.git` 后缀、空段、`.`、`..`、控制字符、百分号编码斜杠、反斜杠、多重编码穿越、用户信息、片段与显式端口，并将路径严格限制在最多 32 段且规范化总长不超过 1024 字节。不代理任何 GitHub HTML 页面，也不放行 `/tree/`、`/commits/` 等其他网页路径。开启后顶层方法白名单扩展为 `GET, HEAD, POST`，但仅对已开启的公开下载或元数据路由放行 `HEAD`，`/healthz`、`/metrics` 与所有 Git Smart HTTP 路径的 `HEAD` 仍在限流和并发槽之前返回 `405`。
  - **拨号与重定向隔离**：`isAllowedDialHost` 与 `guardedDial` 仅在 `ENABLE_RAW_DOWNLOAD=true` 时额外允许 `raw.githubusercontent.com:443`，每跳均执行完整 DNS 解析与公网 IP 固定拨号（与 Release、Archive、LFS、Metadata 开关严格隔离）。复用 `doPublicDownloadRequest` 在服务端循环跟随最多 2 跳 `301`/`302`/`307`/`308` 重定向：每跳经 `parseDownloadRedirectTarget` 校验，主机白名单严格隔离为 `{github.com, raw.githubusercontent.com}`，要求 `https` 协议、空查询字符串、无用户信息与显式端口；跳向 `github.com` 时须通过 `actionRawDownload` 路径校验且明确拒绝上游 `Location` 指向 `/blob/`，跳向 `raw.githubusercontent.com` 时须通过 `parseRawHostPath` 校验（沿用首跳的 4–32 段、1024 字节上限、`owner`/`repo` 合法性与非 `.git` 后缀约束）并由规范化路径重建目标 URL；非白名单主机、带查询参数、自环或超过 2 跳均直接返回 `502 Bad Gateway`。
  - **零凭据隔离与无状态流式转发（遵守 ADR-3、ADR-5）**：无论 `ENABLE_AUTH_PASSTHROUGH` 是否开启，首跳与后续跳转均以 `allowAuth=false` 严格剥离 `Authorization` 与 `Cookie`，响应省略 `WWW-Authenticate` 与 `Set-Cookie`，透传 `Range`/`If-Range`/`If-None-Match`/`If-Modified-Since` 请求头及 `Accept-Ranges`/`Content-Range`/`Content-Disposition`/`ETag`/`Last-Modified` 响应头，直接透传无 `Location` 头的 `304 Not Modified` 条件缓存响应，复用现有 32 KiB `copyBufPool` 零落盘流式写出，并共享现有 `MAX_CONCURRENT` 并发槽与全局令牌桶限流。
  - **O(1) 轻量观测（遵守 ADR-7）**：启动日志记录 `raw_download_enabled`；`/metrics` 新增固定 `atomic.Int64` 标量 `gitrelay_raw_downloads_total`；请求日志仅记录 `action="raw_download"` 与 `repo`，严禁输出文件路径、`<ref>`、`Location` 或查询参数。
- **原因与取舍**：在受限网络环境中，服务器初始化脚本、容器构建与用户从浏览器复制的链接高频使用 `curl` 从 `raw.githubusercontent.com`、`github.com/<owner>/<repo>/raw/...` 或 `github.com/<owner>/<repo>/blob/...` 拉取单个脚本或配置文件。将合法 `/blob/` 直接改写为 `raw.githubusercontent.com` 原始文件拉取既免去一次上游跳转、保持零 HTML 代理，又通过默认关闭的独立开关、隔离的 2 跳服务端重定向跟随与零凭据流式转发，在不影响默认安全边界的前提下，避免客户端为了单个文件执行整库 `git clone` 或额外维护第二套代理。
- **接受的代价**：不支持私有仓库 Raw 文件下载（不转发 `Authorization` 或带签名令牌的查询参数）；不代理 GitHub HTML 网页（带 `?plain=1` 等查询参数的 `/blob/` 链接与 `/tree/` 等非文件网页路径仍返回 `400`）；Raw 文件下载与 Git Smart HTTP 共享全局 `MAX_CONCURRENT` 与令牌桶配额。
- **重估条件**：若未来确需支持私有仓库 Raw 文件拉取，需单独评估 `raw.githubusercontent.com` 短期签名令牌与凭据隔离模型，不复用公开零凭据通道。

## ADR-16 通过环境变量配置启动期仓库白名单与黑名单（`ALLOWED_REPOS` / `BLOCKED_REPOS`）

- **决策**：新增可选环境变量 `ALLOWED_REPOS` 与 `BLOCKED_REPOS`（默认均为空，未配置时放行全部语法合法的 GitHub 仓库，保持零破坏性兼容）。规则以逗号分隔，忽略前后空白与空段，仅接受精确仓库规则（`owner/repo`）与组织通配规则（`owner/*`）：启动时统一规范化为小写并去除仓库名末尾可选的单个 `.git` 后缀，随后沿用 `isValidOwner` 与 `isValidRepo` 严格校验语法；任何畸形规则、非法字符、`*/*` 或部分通配（如 `org/app-*`）均在绑定回环监听端口前直接失败退出。解析后的规则编译为不可变的小写 O(1) 哈希表（`allowedOwners`、`allowedRepos`、`blockedOwners`、`blockedRepos`），并在 `ServeHTTP` 完成 `parseTarget` 后、递增各路由上游计数器及读取请求体前完成策略判定：
  - **拒绝优先（deny-overrides-allow）**：命中 `BLOCKED_REPOS` 的仓库一律拒绝；当 `ALLOWED_REPOS` 非空时，未命中 `ALLOWED_REPOS` 的仓库一律拒绝。
  - **统一拒绝响应与观测**：被策略拦截的请求在拨号上游前经 `writeTargetError` 返回 HTTP `403 Forbidden`（`POST /info/lfs/objects/batch` 返回 `application/vnd.git-lfs+json` 错误体 `{"message":"repository not allowed"}`，其余路由返回纯文本 `repository not allowed`），结构化日志记录 `error_kind="repo_not_allowed"`（不记录原始 URL、查询参数、`Authorization` 或 `Cookie`），`/metrics` 新增 O(1) 标量计数器 `gitrelay_rejected_repo_policy_total`（不引入按组织或仓库展开的高基数标签）。
  - **重定向目标同源校验与边界说明**：`parseRedirectTarget`（Git Smart HTTP `info/refs` 改写）与 `parseDownloadRedirectTarget`（Release / Archive / Raw 服务端跟随）在重定向目标指向 `github.com` 或 `raw.githubusercontent.com` 时执行相同的仓库策略校验；若上游仓库改名或转移至策略外的仓库，立即返回 `502 Bad Gateway`（`error_kind="upstream_redirect"`）且不泄露或跟随被禁止的目标。对于 `actionLFSObjectDownload`：指向 `media.githubusercontent.com` 的请求必须匹配 `/media/<owner>/<repo>/<ref>/<path...>`，在 `parseUpstreamURL` 提取并校验 `<owner>` 与 `<repo>` 后于 `ServeHTTP` 拨号前直接执行仓库策略校验（畸形路径返回 `400`），且 LFS batch 响应改写阶段同样以该解析器校验 `media.githubusercontent.com` 下载链接的仓库与当前 batch 请求一致并通过 `RepoPolicy`（否则返回 `502`）；其余 LFS 对象存储主机（`objects.githubusercontent.com`、`github-cloud.githubusercontent.com`、`github-cloud.s3.amazonaws.com`）的 URL 不包含 `owner/repo`，其仓库策略在 `POST /info/lfs/objects/batch` 阶段生效。此外，Release/Archive 重定向至 `codeload.github.com` 或对象存储主机（`release-assets.githubusercontent.com` / `objects.githubusercontent.com`）的下载跳不再按仓库策略重新评估（已在初始请求及 `github.com` 跳转阶段完成校验）。
- **原因与取舍**：在多人共享或 CI 专用 VPS 中，前置反代仅能按源 IP/mTLS 限制接入方，无法把转发范围收敛到指定组织或仓库。通过无依赖的启动期环境变量与 O(1) 静态映射实现仓库级访问控制，既防止非预期仓库消耗出口带宽，又不引入正则 ReDoS 风险、外部状态或运行期锁竞争。
- **接受的代价**：不支持正则表达式、部分前缀通配（如 `org/app-*`）与免重启热更新；调整策略需更新环境文件并重启 `gitrelay`（`systemctl restart gitrelay`）。
- **重估条件**：若未来需要在超大规模多租户场景下支持动态策略热更新或按用户差异化配额，应单独评估外部控制面，而不在无状态转发路径中引入正则或动态高基数指标。



