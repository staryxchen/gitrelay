<div align="center">

# gitrelay

面向低配个人 VPS 的无状态 GitHub Git Smart HTTP 中继

[![CI](https://img.shields.io/github/actions/workflow/status/staryxchen/gitrelay/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/staryxchen/gitrelay/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/staryxchen/gitrelay?style=flat-square&label=Release)](https://github.com/staryxchen/gitrelay/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/staryxchen/gitrelay?style=flat-square&label=Go)](go.mod)
[![Zero Dependencies](https://img.shields.io/badge/dependencies-zero-brightgreen?style=flat-square)](go.mod)
[![License](https://img.shields.io/github/license/staryxchen/gitrelay?style=flat-square&label=License)](LICENSE)

[客户端使用](docs/client.md) · [服务端部署](docs/server.md) · [架构设计](docs/design.md) · [开发指南](AGENTS.md)

</div>

---

在 GitHub 仓库地址前拼接你自己的中继域名，即可加速 `git clone` 和 `git fetch`：

```sh
git clone https://relay.example.com/https://github.com/OWNER/REPO
git clone https://relay.example.com/https://github.com/OWNER/REPO.git
```

默认仅转发 Git Smart HTTP 只读请求；开启独立的可选开关后，支持私密仓库按需透传认证、`git push`、公开 Release 资产、公开 Archive 源码包与公开 Raw 文件流式下载加速、只读 Git LFS 拉取，以及公开 Release/Tag 元数据 API（`ENABLE_RELEASE_METADATA`）查询。它不是开放代理、不是 HTTP `CONNECT` 隧道，也不是 GitHub 网页镜像。

## 核心特性

- **协议与路径兼容**：支持 Git Smart HTTP v0/v2、`gzip` 请求体，兼容带/不带 `.git` 后缀写法以及改名仓库的 `info/refs` 安全重定向；可选支持公开 Release 资产（`HEAD` 与 `Range` 断点续传）、公开 Archive 源码包（`.tar.gz` / `.zip`）与公开 Raw 文件（`raw.githubusercontent.com`、`github.com/.../raw/...` 及直接改写至 `raw.githubusercontent.com` 的 `github.com/.../blob/...`）受限 2 跳服务端流式下载、只读 Git LFS batch 改写与白名单对象存储流式拉取（以上对象下载路径均支持 `If-None-Match` / `If-Modified-Since` 的 `304` 条件缓存），以及公开 Release/Tag 元数据 API（`ENABLE_RELEASE_METADATA`，`api.github.com` 5 个只读端点，支持 `304` 条件缓存并透传 `X-RateLimit-*`、`Retry-After` 与原样 `Link` 分页头）。
- **零依赖低配裁剪**：仅使用 Go 标准库实现，无本地磁盘缓存，固定 32 KiB 缓冲池流式转发并原样透传压缩流。
- **分层安全隔离**：进程强制仅监听本机回环地址，TLS 与公网访问控制（源 IP 白名单、mTLS 等）统一交由宿主机反代（Caddy / Nginx）。
- **零服务端凭据**：不保存常驻 PAT，私密仓库与 `git push` 均通过默认关闭的显式开关按需透传客户端凭据；公开 Release / Archive / Raw 下载、LFS 对象存储下载及公开 Release/Tag 元数据 API（`ENABLE_RELEASE_METADATA`）绝不透传 `Authorization` 或 `Cookie`。
- **O(1) 轻量观测**：结构化 JSON 日志输出到 `journald`，回环 `/metrics` 暴露固定标量指标，无需外部监控栈。

## 能力与可选开关

| 能力 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| 公开仓库 `clone` / `fetch` | — | 开启 | 仅转发 `https://github.com:443` Git Smart HTTP 只读请求 |
| 私密仓库凭据透传 | `ENABLE_AUTH_PASSTHROUGH` | `false` | 按需透传客户端 `Authorization`（仅限 `github.com`）与 `401` `WWW-Authenticate` |
| `git push` 推送 | `ENABLE_PUSH` | `false` | 放行 `git-receive-pack`（启动时要求同时开启 `ENABLE_AUTH_PASSTHROUGH=true`） |
| 公开 Release 资产下载 | `ENABLE_RELEASE_DOWNLOAD` | `false` | 放行 `GET`/`HEAD`，支持 `Range` 断点续传、`If-None-Match`/`If-Modified-Since` `304` 条件缓存与最多 2 跳白名单域名流式跟随，零凭据透传 |
| 公开 Archive 源码包下载 | `ENABLE_ARCHIVE_DOWNLOAD` | `false` | 放行 `GET`/`HEAD`（`.tar.gz`/`.zip`），支持 `If-None-Match`/`If-Modified-Since` `304` 条件缓存，最多 2 跳跟随至 `codeload.github.com`，零凭据透传 |
| 公开 Raw 文件下载 | `ENABLE_RAW_DOWNLOAD` | `false` | 放行 `GET`/`HEAD` 访问 `raw.githubusercontent.com`、`github.com/.../raw/...` 与 `github.com/.../blob/...`（直接改写至 `raw.githubusercontent.com`，不代理 HTML），支持 `Range`、`If-None-Match`/`If-Modified-Since` `304` 条件缓存与最多 2 跳跟随，零凭据透传 |
| 只读 Git LFS 拉取 | `ENABLE_LFS` | `false` | 放行 LFS batch 下载并改写 `href` 至中继，流式代理白名单对象存储下载（支持 `Range` 与 `If-None-Match`/`If-Modified-Since` `304` 条件缓存，零存储凭据透传） |
| 公开 Release/Tag 元数据 API | `ENABLE_RELEASE_METADATA` | `false` | 放行 `GET`/`HEAD` 查询 `api.github.com` 5 个只读 Release/Tag 端点（`4 MiB` 上限，零凭据透传，支持 `304` 条件缓存并透传 `X-RateLimit-*`、`Retry-After` 与原样 `Link` 分页头） |
| 根路径纯文本用法与能力页 | `ENABLE_LANDING_PAGE` | `true` | 在 `GET /` 返回 `text/plain` 用法模板与当前实例已开启的能力清单；设为 `false` 时返回 `400` |
| 仓库白名单 / 黑名单 | `ALLOWED_REPOS` / `BLOCKED_REPOS` | 空 | 可选启动期逗号分隔 `owner/repo` 与 `owner/*` 访问策略（拒绝优先），在拨号上游前返回 `403` 并复核 `github.com` 重定向目标 |

## 工作原理

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/architecture-light.svg">
  <img alt="gitrelay 工作原理架构图：展示客户端经宿主机反代与本地回环 gitrelay 流式转发至 GitHub 上游的边界与拦截路径，详见下方文字说明" src="docs/assets/architecture-light.svg" width="100%">
</picture>

<details>
<summary>查看架构图文字说明</summary>

**信任边界**

- **Personal VPS（`stateless · zero disk cache`，无状态、无本地磁盘缓存）**：包含宿主机反代（Edge Proxy）、`gitrelay`、`O(1) 轻量观测`与越界拒绝模块；客户端（Client）与 GitHub 上游（Upstream）位于 VPS 边界之外。

**核心组件**

1. **Client（`git / curl`，位于 Personal VPS 外部）**：发起 `clone / fetch / push` 及可选的 `Release / Archive / Raw / 只读 Git LFS` 下载与 `Release/Tag 元数据 API` 请求，按需透传客户端凭据。
2. **Edge Proxy（`Caddy / Nginx`，位于 Personal VPS 内部）**：负责 `TLS 终结 (:443)`、`IP 白名单 / mTLS` 与公网访问控制。
3. **`gitrelay`（`127.0.0.1:8080`，位于 Personal VPS 内部）**：执行 `Smart HTTP v0/v2 校验`、`限流 + 并发槽保护`、`32 KiB 缓冲池流式转发`、`公网 IP 固定拨号 (防 SSRF)`，并保持`零第三方依赖 · 零常驻凭据`。
4. **GitHub Upstream（`github.com:443` 及按开关启用的 GitHub 白名单域名，位于 Personal VPS 外部）**：提供 `Git Smart HTTP` 以及可选的 `Release / Archive / Raw / 只读 Git LFS / Release/Tag 元数据 API` 上游服务。
5. **`O(1) 轻量观测`（位于 Personal VPS 内部）**：提供结构化 `JSON 日志` 与回环 `/metrics` 指标。
6. **`400 / 403 / 405 / 502 直接拒绝`（位于 Personal VPS 内部）**：直接拒绝非法路径、未开启的可选能力与仓库访问策略限制、`CONNECT` 请求与私网 IP 目标。

**请求与数据流向**

1. **Client → Edge Proxy**：通过 `HTTPS` 访问 `relay.example.com` 公网入口。
2. **Edge Proxy → `gitrelay`**：通过本地回环 `HTTP`（`loopback`）转发至 `127.0.0.1:8080`。
3. **`gitrelay` → GitHub Upstream**：通过 `HTTPS` 流式透传至 `github.com:443`（及按开关启用的白名单上游）。
4. **`gitrelay` → 直接拒绝（越界拦截）**：命中非法路径、未开启能力/仓库策略限制、`CONNECT` 或私网 IP 时，直接返回 `400 / 403 / 405 / 502`。
5. **`gitrelay` → `O(1) 轻量观测`**：输出结构化 `JSON 日志` 并更新回环 `/metrics` 固定标量指标。

</details>

## 不支持

- 客户端直接访问除 `github.com` 以外的任意域名（服务端仅在显式开启对应开关时，按隔离白名单放行 Release/Archive 重定向、`ENABLE_RAW_DOWNLOAD=true` 时的 `raw.githubusercontent.com`、`ENABLE_LFS=true` 时的 GitHub LFS 对象存储主机，或 `ENABLE_RELEASE_METADATA=true` 时 `api.github.com` 的 5 个只读 Release/Tag 元数据端点）。
- 私有仓库的 Release 附件、源码 Archive 或 Raw 文件和 GitHub 网页镜像（`/blob/` 仅在 `ENABLE_RAW_DOWNLOAD=true` 时直接改写为 `raw.githubusercontent.com` 原始文件拉取，不代理 HTML 页面）。
- HTTP `CONNECT` 正向隧道、Git LFS 对象上传（`PUT`）与非 GitHub 第三方 LFS 服务器。
- 本地磁盘缓存与服务端常驻 GitHub 凭据存储。

## 文档

- [客户端使用指南](docs/client.md)
- [服务端部署与运维](docs/server.md)
- [架构设计与核心取舍](docs/design.md)
- [开发与 AI 协作指南](AGENTS.md)
