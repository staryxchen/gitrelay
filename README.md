# gitrelay

面向低配个人 VPS 的无状态 GitHub Git Smart HTTP 中继。在 GitHub 仓库地址前拼接你自己的中继域名，即可加速 `git clone` 和 `git fetch`：

```sh
git clone https://relay.example.com/https://github.com/OWNER/REPO
git clone https://relay.example.com/https://github.com/OWNER/REPO.git
```

默认仅转发只读请求；开启可选配置后支持私密仓库按需透传认证与 `git push`。它不是开放代理、不是 HTTP `CONNECT` 隧道，也不是 GitHub 网页镜像。

## 核心特性

- **协议与路径兼容**：支持 Git Smart HTTP v0/v2、`gzip` 请求体，兼容带/不带 `.git` 后缀写法以及改名仓库的 `info/refs` 安全重定向。
- **零依赖低配裁剪**：仅使用 Go 标准库实现，无本地磁盘缓存，固定 32 KiB 缓冲池流式转发并原样透传压缩流。
- **分层安全隔离**：进程强制仅监听本机回环地址，TLS 与公网访问控制（源 IP 白名单、mTLS 等）统一交由宿主机反代（Caddy / Nginx）。
- **零服务端凭据**：不保存常驻 PAT，私密仓库与 `git push` 均通过默认关闭的显式开关按需透传客户端凭据。
- **O(1) 轻量观测**：结构化 JSON 日志输出到 `journald`，回环 `/metrics` 暴露固定标量指标，无需外部监控栈。

## 工作原理

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/architecture-light.svg">
  <img alt="gitrelay 工作原理架构图" src="docs/assets/architecture-light.svg" width="100%">
</picture>

## 不支持

- 除 `github.com` 以外的任何域名。
- Release 附件、源码 Archive、`raw.githubusercontent.com` 文件和 GitHub 网页镜像。
- HTTP `CONNECT` 正向隧道和 Git LFS。
- 本地磁盘缓存与服务端常驻 GitHub 凭据存储。

## 文档

- [客户端使用指南](docs/client.md)
- [服务端部署与运维](docs/server.md)
- [架构设计与核心取舍](docs/design.md)
- [开发与 AI 协作指南](AGENTS.md)
