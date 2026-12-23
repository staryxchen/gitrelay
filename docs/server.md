# 服务端部署与运维

`gitrelay` 不内置登录鉴权，强制只监听本机回环地址。公网访问控制必须在前端反向代理或防火墙完成（如固定源 IP 白名单、mTLS 客户端证书或私网组网），不要把 `127.0.0.1:8080` 无保护暴露到公网。

## 0. 安装 Caddy（可选）

如果服务器已经在 80 和 443 端口运行了 Caddy 或 Nginx，跳过本节。Debian 和 Ubuntu 可通过官方软件源安装 Caddy 2：

```sh
apt-get update
apt-get install -y debian-keyring debian-archive-keyring apt-transport-https curl
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | tee /etc/apt/sources.list.d/caddy-stable.list
apt-get update
apt-get install -y caddy
```

其他发行版参考 [Caddy 官方安装文档](https://caddyserver.com/docs/install)。安装后确认防火墙放行 TCP 80 和 443，且域名 A 记录已指向服务器公网 IPv4。

## 1. 安装二进制与 systemd 服务

先在本地按 [AGENTS.md](../AGENTS.md) 编译出 `bin/gitrelay`，连同 `deploy/gitrelay.service` 上传到 Linux 服务器后执行。没有 Go 环境的服务器可先执行[第 4 节](#4-从-github-release-校验升级与回滚)的步骤 1 至 4 安装预编译二进制（记得清理临时目录），再跳过下面第一行：

```sh
install -m 0755 gitrelay /usr/local/bin/gitrelay
install -m 0644 gitrelay.service /etc/systemd/system/gitrelay.service
systemctl daemon-reload
systemctl enable --now gitrelay
systemctl status gitrelay --no-pager
(
  if [ -f /etc/gitrelay/gitrelay.env ]; then set -a; . /etc/gitrelay/gitrelay.env; fi
  ok=0
  for _ in $(seq 1 20); do
    if /usr/local/bin/gitrelay healthcheck; then ok=1; break; fi
    sleep 0.5
  done
  [ "$ok" -eq 1 ]
)
```

服务默认监听 `127.0.0.1:8080`，无需额外环境变量即可启动。调整配置可参考 `deploy/gitrelay.env.example` 创建 `/etc/gitrelay/gitrelay.env`，修改后执行 `systemctl restart gitrelay`。`deploy/gitrelay.service` 已配置非 root 动态用户、只读根目录及低配资源上限（`GOMEMLIMIT=128MiB`、`MemoryHigh=128M`、`MemoryMax=192M`、`CPUQuota=100%`、`Nice=5`、`TasksMax=64`）。

## 2. 接入宿主机 Caddy 2

参考 `deploy/gitrelay.caddy`，把站点块追加到 `/etc/caddy/Caddyfile` 末尾：

- 将 `relay.example.com` 换成独立子域名，避免与其他代理混在同一个站点块。
- 将 `<ALLOWED_CLIENT_IP>` 替换为允许访问的固定出口 IP，多个 IP 用空格分隔；站点通过 `handle @allowed { ... } handle { abort }` 实现默认拒绝。
- `/healthz` 和 `/metrics` 对公网返回 `404`，只在本机回环调试查看。
- `log` 块保留 `level ERROR`，并通过 `format filter`（显式 `wrap json` 以同时兼容 Caddy 2.6.x 与 2.7+）删除 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization` 与 `resp_headers>Set-Cookie`。
- `flush_interval -1` 必须保留，防止反代缓冲 packfile 或拖慢进度输出。若使用 Nginx，对应设置 `proxy_buffering off;` 与 `allow <IP>; deny all;`。

修改后先备份并校验，不要直接重启线上 Caddy：

```sh
cp /etc/caddy/Caddyfile /etc/caddy/Caddyfile.bak
caddy validate --config /etc/caddy/Caddyfile
systemctl reload caddy
```

如果线上 `/etc/caddy/Caddyfile` 原本有自定义 `:80` 重定向块，重载前可用 `caddy adapt --config /etc/caddy/Caddyfile --pretty` 检查新域名的路由与证书策略。

如果宿主机 Caddy 安装了第三方 `listener_wrappers` 插件，热重载后检查 443 端口监听数量：

```sh
ss -tlnp | grep :443
```

正常情况下 `:443` 只应有一条监听记录。若同一 Caddy 进程同时挂着多条 `*:443` 监听，说明热重载未释放旧套接字，新旧配置会在 `SO_REUSEPORT` 下随机分流，导致新域名 TLS 握手偶发 `tlsv1 alert internal error`（`no certificate available`）。确认 `caddy validate` 通过且现有插件状态已持久化到磁盘后，执行一次 `systemctl restart caddy` 清理旧套接字并复查 `ss -tlnp | grep :443`。

### 2.1 用 ops.sh 维护白名单

`scripts/ops.sh` 只修改目标站点块的 `@allowed remote_ip` 行，不改动也不重启 `gitrelay`。手工编辑 `/etc/caddy/Caddyfile` 依然有效，两种方式可混用。

```sh
./scripts/ops.sh allow-list
./scripts/ops.sh allow-add 203.0.113.10
./scripts/ops.sh allow-add 2001:db8::/32
./scripts/ops.sh allow-remove 198.51.100.20
./scripts/ops.sh allow-add --restart 203.0.113.11
```

- 改写前备份为 `/etc/caddy/Caddyfile.bak.ops`，再执行 `caddy validate`。校验失败时还原备份并跳过重载。校验通过后执行 `systemctl reload caddy`，传入 `--restart` 时改为 `systemctl restart caddy`。
- 重复添加已有 IP 或删除不存在的 IP 时输出 `unchanged` 并返回 `0`，不写文件也不重载。
- 拒绝删除最后一个白名单条目，避免生成空的 `remote_ip`。
- 只接受合法 IPv4、IPv6 与 CIDR。
- 重载后检查 `:443` 监听。同一 Caddy 进程出现多条监听时打印 `[WARN]`，提示改用 `--restart`。
- `Caddyfile` 中只有一个站点含 `@allowed remote_ip` 时自动选中，有多个时用 `--site relay.example.com` 指定。路径可用 `--caddyfile` 或环境变量 `CADDYFILE` 覆盖。

## 3. 限制 journald 日志容量（建议）

`gitrelay` 与宿主机 Caddy 的标准输出均由 `systemd-journald` 收集，默认按根分区容量的 10% 且封顶 4 GiB 自动轮转。查看当前日志占用与生效上限可执行：

```sh
journalctl --disk-usage
systemd-analyze cat-config systemd/journald.conf | grep -vE '^[[:space:]]*(#|$)'
```

小容量 VPS 建议通过 drop-in 收紧容量与保留期：

```sh
mkdir -p /etc/systemd/journald.conf.d
cat <<'EOF' > /etc/systemd/journald.conf.d/99-limit.conf
[Journal]
SystemMaxUse=200M
SystemMaxFileSize=32M
MaxRetentionSec=14day
EOF
systemctl restart systemd-journald
journalctl --vacuum-size=200M --vacuum-time=14d
journalctl --disk-usage
```

## 4. 从 GitHub Release 校验、升级与回滚

无 Go 环境的 Linux 服务器可直接下载 GitHub Release 静态二进制完成原地升级：

1. 指定版本 `VERSION`（正式版填 `v0.1.0` 等标签，每日构建填 `nightly`），映射当前架构并下载二进制与 `SHA256SUMS`：

```sh
VERSION="v0.1.0"
case "$(uname -m)" in
  x86_64) ARCH="amd64" ;;
  aarch64) ARCH="arm64" ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
BIN="gitrelay-linux-${ARCH}"
BASE_URL="https://github.com/staryxchen/gitrelay/releases/download/${VERSION}"
TMP_DIR="$(mktemp -d)"

curl -fsSL -o "${TMP_DIR}/${BIN}" "${BASE_URL}/${BIN}"
curl -fsSL -o "${TMP_DIR}/SHA256SUMS" "${BASE_URL}/SHA256SUMS"
```

2. 优先使用 GitHub CLI（`gh`）校验二进制的 SLSA 构建来源证明（确认构建来自 `staryxchen/gitrelay` 官方工作流）：

```sh
gh attestation verify "${TMP_DIR}/${BIN}" --repo staryxchen/gitrelay
```

若当前环境未安装 `gh`（或需要额外核对下载完整性），可使用同次发布的 `SHA256SUMS` 作为回退校验（文件包含 `amd64` 与 `arm64` 两个条目，精确提取当前架构单行后校验）：

```sh
(
  cd "${TMP_DIR}" &&
  awk -v bin="${BIN}" '$2 == bin || $2 == "*" bin { line = $0; n++ } END { if (n == 1) print line; else exit 1 }' SHA256SUMS | sha256sum -c -
)
```

3. 升级前不要对早期无 `--version` 支持的旧二进制运行该参数，只对刚校验通过的新二进制预检版本输出：

```sh
chmod 0755 "${TMP_DIR}/${BIN}"
"${TMP_DIR}/${BIN}" --version
```

4. 备份旧二进制，再用同文件系统内 `install` + `mv -f` 原子替换 `/usr/local/bin/gitrelay`（避免直接覆盖运行中进程触发 `ETXTBSY`）：

```sh
if [ -f /usr/local/bin/gitrelay ]; then
  install -m 0755 /usr/local/bin/gitrelay /usr/local/bin/gitrelay.bak
fi
install -m 0755 "${TMP_DIR}/${BIN}" /usr/local/bin/gitrelay.new
mv -f /usr/local/bin/gitrelay.new /usr/local/bin/gitrelay
```

5. `gitrelay.service` 使用 `Type=simple`，`systemctl restart gitrelay` 会在监听绑定前返回。重启后核对版本并轮询健康检查，确认通过再清理临时目录：

```sh
systemctl restart gitrelay
/usr/local/bin/gitrelay --version
(
  if [ -f /etc/gitrelay/gitrelay.env ]; then set -a; . /etc/gitrelay/gitrelay.env; fi
  ok=0
  for _ in $(seq 1 20); do
    if /usr/local/bin/gitrelay healthcheck; then ok=1; break; fi
    sleep 0.5
  done
  [ "$ok" -eq 1 ]
)
systemctl is-active --quiet gitrelay
rm -rf "${TMP_DIR}"
```

6. 若升级后验证失败，用备份文件原子回滚并重启：

```sh
install -m 0755 /usr/local/bin/gitrelay.bak /usr/local/bin/gitrelay.rollback
mv -f /usr/local/bin/gitrelay.rollback /usr/local/bin/gitrelay
systemctl restart gitrelay
(
  if [ -f /etc/gitrelay/gitrelay.env ]; then set -a; . /etc/gitrelay/gitrelay.env; fi
  ok=0
  for _ in $(seq 1 20); do
    if /usr/local/bin/gitrelay healthcheck; then ok=1; break; fi
    sleep 0.5
  done
  [ "$ok" -eq 1 ]
)
systemctl is-active --quiet gitrelay
```

## 5. 开启可选能力（私密仓库、git push、Release 与 Archive 下载）

`gitrelay` 默认剥离所有认证头、拒绝 `git-receive-pack` 且拒绝 Release 与 Archive 路径，也不在服务端保存任何 GitHub PAT（决策取舍见 [ADR-5](design.md#adr-5-零服务端凭据原则与标准-http-认证透传)、[ADR-9](design.md#adr-9-可选打开-git-push-且重定向保持只读)、[ADR-10](design.md#adr-10-可选开启公开-github-release-资产流式下载加速) 与 [ADR-11](design.md#adr-11-可选开启公开-github-archive-源码包流式下载加速)）。客户端配置见 [客户端使用指南](client.md)。

### 5.1 核查宿主机 Caddy 日志脱敏

开启凭据透传或推送前，先确认 `/etc/caddy/Caddyfile` 已包含 `deploy/gitrelay.caddy` 中的 `format filter` 规则，并检查 `caddy adapt` 结果：

```sh
caddy validate --config /etc/caddy/Caddyfile
caddy adapt --config /etc/caddy/Caddyfile --pretty
```

核对两项关键条件：

- 全局 `apps.http.servers` 未启用 `"log_credentials": true`。站点块内的 `format filter` 只作用于 `http.log.access`，而上游连接失败写入 `http.log.error` 时依赖该项保持关闭以将 `Authorization` 与 `Cookie` 替换为 `REDACTED`。
- 站点日志编码器使用 `filter` 并包含 `wrap: json`，且将 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization` 与 `resp_headers>Set-Cookie`（JSON 输出中 `>` 转义为 `\u003e`）全部设为 `delete`。

校验无误后执行 `systemctl reload caddy` 并确认运行状态正常（若存在 `listener_wrappers` 插件，按第 2 节复查 `ss -tlnp | grep :443`）。

### 5.2 开启私密仓库凭据透传

完成 5.1 节后，在 `/etc/gitrelay/gitrelay.env` 启用 `ENABLE_AUTH_PASSTHROUGH=true` 并重启服务：

```sh
mkdir -p /etc/gitrelay
touch /etc/gitrelay/gitrelay.env
if grep -q '^ENABLE_AUTH_PASSTHROUGH=' /etc/gitrelay/gitrelay.env; then
  sed -i 's/^ENABLE_AUTH_PASSTHROUGH=.*/ENABLE_AUTH_PASSTHROUGH=true/' /etc/gitrelay/gitrelay.env
else
  echo 'ENABLE_AUTH_PASSTHROUGH=true' >> /etc/gitrelay/gitrelay.env
fi
systemctl restart gitrelay
./scripts/ops.sh status
```

确认输出中的 `[OK] features:` 包含 `auth_passthrough=true`。此时只允许拉取与克隆私密仓库，`git push` 仍返回 `403`。

### 5.3 开启 git push

仅当 `ENABLE_AUTH_PASSTHROUGH=true` 且 `ENABLE_PUSH=true` 时放行 `git-receive-pack`；若仅开启 `ENABLE_PUSH=true` 而未打开认证透传，进程拒绝启动并报错 `ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true`。推送请求体上限由 `GIT_PUSH_MAX_BYTES` 控制（默认 128 MiB，最大 1 GiB，超限返回 `413`）。

完成 5.1 节后更新 `/etc/gitrelay/gitrelay.env` 并核对运行状态：

```sh
mkdir -p /etc/gitrelay
touch /etc/gitrelay/gitrelay.env
grep -q '^ENABLE_AUTH_PASSTHROUGH=' /etc/gitrelay/gitrelay.env || echo 'ENABLE_AUTH_PASSTHROUGH=true' >> /etc/gitrelay/gitrelay.env
grep -q '^ENABLE_PUSH=' /etc/gitrelay/gitrelay.env || echo 'ENABLE_PUSH=true' >> /etc/gitrelay/gitrelay.env
grep -q '^GIT_PUSH_MAX_BYTES=' /etc/gitrelay/gitrelay.env || echo 'GIT_PUSH_MAX_BYTES=134217728' >> /etc/gitrelay/gitrelay.env
sed -i 's/^ENABLE_AUTH_PASSTHROUGH=.*/ENABLE_AUTH_PASSTHROUGH=true/' /etc/gitrelay/gitrelay.env
sed -i 's/^ENABLE_PUSH=.*/ENABLE_PUSH=true/' /etc/gitrelay/gitrelay.env
systemctl restart gitrelay
./scripts/ops.sh status
```

确认输出中的 `[OK] features:` 包含 `auth_passthrough=true` 与 `push=true`。

### 5.4 开启公开 Release 资产流式下载

公开 Release 下载独立于凭据透传（不会向任何上游转发 `Authorization` 或 `Cookie`）。在 `/etc/gitrelay/gitrelay.env` 中启用 `ENABLE_RELEASE_DOWNLOAD=true` 并重启服务：

```sh
mkdir -p /etc/gitrelay
touch /etc/gitrelay/gitrelay.env
if grep -q '^ENABLE_RELEASE_DOWNLOAD=' /etc/gitrelay/gitrelay.env; then
  sed -i 's/^ENABLE_RELEASE_DOWNLOAD=.*/ENABLE_RELEASE_DOWNLOAD=true/' /etc/gitrelay/gitrelay.env
else
  echo 'ENABLE_RELEASE_DOWNLOAD=true' >> /etc/gitrelay/gitrelay.env
fi
systemctl restart gitrelay
./scripts/ops.sh status
```

确认输出中的 `[OK] features:` 包含 `release_download=true`。开启后仅放行 `GET` 与 `HEAD` 的公开 Release 下载路径，服务端最多跟随 2 跳并仅允许拨号 `github.com:443`、`release-assets.githubusercontent.com:443` 与 `objects.githubusercontent.com:443`。

### 5.5 开启公开 Archive 源码包流式下载

公开 Archive 下载同样独立于凭据透传（不会向任何上游转发 `Authorization` 或 `Cookie`）。在 `/etc/gitrelay/gitrelay.env` 中启用 `ENABLE_ARCHIVE_DOWNLOAD=true` 并重启服务：

```sh
mkdir -p /etc/gitrelay
touch /etc/gitrelay/gitrelay.env
if grep -q '^ENABLE_ARCHIVE_DOWNLOAD=' /etc/gitrelay/gitrelay.env; then
  sed -i 's/^ENABLE_ARCHIVE_DOWNLOAD=.*/ENABLE_ARCHIVE_DOWNLOAD=true/' /etc/gitrelay/gitrelay.env
else
  echo 'ENABLE_ARCHIVE_DOWNLOAD=true' >> /etc/gitrelay/gitrelay.env
fi
systemctl restart gitrelay
./scripts/ops.sh status
```

确认输出中的 `[OK] features:` 包含 `archive_download=true`。开启后仅放行 `GET` 与 `HEAD` 的公开 Archive 路径（`.tar.gz` / `.zip`），服务端最多跟随 2 跳并仅允许拨号 `github.com:443` 与 `codeload.github.com:443`。

## 6. 配置、日志与 `/metrics` 参考

### 6.1 环境变量

全部环境变量均为可选，未设置时直接使用默认值：

| 环境变量 | 默认值 | 校验规则 |
|---|---|---|
| `LISTEN_ADDR` | `127.0.0.1:8080` | 必须是本机回环地址（`127.0.0.1`、`::1` 或 `localhost`），端口 `1` 到 `65535` |
| `MAX_CONCURRENT` | `8` | 全局并发槽上限，整数 `1` 到 `10000`，超出返回 `429` |
| `REQUESTS_PER_SECOND` | `10` | 全局令牌桶每秒补充数，整数 `1` 到 `10000` |
| `REQUEST_BURST` | `20` | 全局令牌桶突发容量，整数 `1` 到 `10000` |
| `GIT_REQUEST_MAX_BYTES` | `33554432` | `POST /git-upload-pack` 请求体上限，默认 32 MiB，最大 1 GiB |
| `GIT_PUSH_MAX_BYTES` | `134217728` | `POST /git-receive-pack` 请求体上限，默认 128 MiB，最大 1 GiB。变量出现时即校验，即使 `ENABLE_PUSH=false` |
| `ENABLE_AUTH_PASSTHROUGH` | `false` | 布尔值（Go `strconv.ParseBool`），空值或非法值拒绝启动。开启后仅向 `https://github.com` 透传 `Authorization` 并在 `401` 时返回 `WWW-Authenticate` |
| `ENABLE_PUSH` | `false` | 布尔值，规则同上。为 `true` 时要求同时 `ENABLE_AUTH_PASSTHROUGH=true` 否则拒绝启动，打开后放行 `git-receive-pack` |
| `ENABLE_RELEASE_DOWNLOAD` | `false` | 布尔值，规则同上。开启后放行公开 GitHub Release 资产流式下载（`GET`/`HEAD`，最多 2 跳白名单域名重定向，零凭据透传） |
| `ENABLE_ARCHIVE_DOWNLOAD` | `false` | 布尔值，规则同上。开启后放行公开 GitHub Archive 源码包流式下载（`GET`/`HEAD`，`.tar.gz`/`.zip`，最多 2 跳至 `codeload.github.com`，零凭据透传） |

### 6.2 常用排查命令

`scripts/ops.sh status` 一次汇总 `gitrelay` 与 Caddy 的 `systemd` 状态、`gitrelay --version` 二进制版本、`/etc/gitrelay/gitrelay.env` 中各可选能力开关状态、`gitrelay healthcheck`、回环 `/metrics` 摘要（含存在时的推送与 Release/Archive 下载计数）、`:443` 监听数量、当前白名单，以及最近 `journalctl -u gitrelay` 中的错误与告警条目。任一项 `[FAIL]` 时退出码非 `0`：

```sh
./scripts/ops.sh status
./scripts/ops.sh status --lines 500
```

也可以分别手工查看：

```sh
systemctl status gitrelay --no-pager
journalctl -u gitrelay -n 50 --no-pager
curl -s http://127.0.0.1:8080/metrics
```

### 6.3 日志字段

服务启动时输出 `service started` JSON 日志，包含 `listen`、`version`、`commit`、`built`，以及布尔字段 `auth_passthrough`、`push_enabled`、`release_download_enabled` 和 `archive_download_enabled`。

每条请求输出一行 `request` JSON 日志，包含 `method`、`status`、`req_bytes`、`resp_bytes` 和 `duration_ms`。通过路径校验的请求额外记录 `action`（`info_refs`、`upload_pack`、`receive_pack`、`release_download` 或 `archive_download`）、`repo`（校验后的 `owner/repo`）与 `upstream_ms`（上游请求耗时毫秒数）。

发生拒绝或失败时附加 `error_kind`。所有日志均不记录 `Authorization`、`Cookie`、原始 URL、查询参数、请求头、Release/Archive 文件名或重定向 `Location`。其中 `feature_disabled` 表示请求命中了结构合法但服务端未开启的可选能力路由（`git push`、公开 Release 或公开 Archive 下载，响应 `403`），`invalid_target` 表示 URL 格式错误或不支持的 GitHub 路径（响应 `400`），`upstream_redirect` 表示未通过重定向校验（响应 `502`，含 `git-receive-pack` 上的 `3xx` 或 Release/Archive 非白名单跳转），`upstream_redirect_loop` 表示重定向自环（响应 `502`），`upstream_redirect_limit` 表示 Release/Archive 跳转超过 2 跳上限（响应 `502`）；校验通过的 `info/refs` 改写或 Release/Archive 2 跳内跟随不设置 `error_kind`。

### 6.4 `/metrics` 指标

`/metrics` 仅在回环地址访问，输出标准 Prometheus 文本格式。所有指标均为固定 `atomic.Int64` 标量，无高基数标签：

| 指标名 | 类型 | 含义 |
|---|---|---|
| `gitrelay_requests_total` | counter | 收到的总请求数 |
| `gitrelay_info_refs_total` | counter | `GET /info/refs` 请求数，包含 `git-upload-pack` 与 `git-receive-pack` |
| `gitrelay_upload_pack_total` | counter | `POST /git-upload-pack` 请求数 |
| `gitrelay_receive_pack_total` | counter | `POST /git-receive-pack` 请求数。未开启推送时保持 `0` |
| `gitrelay_release_downloads_total` | counter | 公开 Release 资产流式下载（`GET`/`HEAD`）请求数。未开启 `ENABLE_RELEASE_DOWNLOAD` 时保持 `0` |
| `gitrelay_archive_downloads_total` | counter | 公开 Archive 源码包流式下载（`GET`/`HEAD`）请求数。未开启 `ENABLE_ARCHIVE_DOWNLOAD` 时保持 `0` |
| `gitrelay_active_requests` | gauge | 当前正在处理的请求数 |
| `gitrelay_request_bytes_total` | counter | 上行 `git-upload-pack` 与 `git-receive-pack` 请求体累计字节数 |
| `gitrelay_response_bytes_total` | counter | 下行响应累计字节数 |
| `gitrelay_upstream_errors_total` | counter | 上游失败、5xx、被拒绝的重定向、重定向自环和断流次数。校验通过的 `info/refs` 重定向不计入 |
| `gitrelay_client_aborts_total` | counter | 客户端主动取消或断连次数 |
| `gitrelay_rejected_rate_limit_total` | counter | 触发令牌桶限流返回 `429` 次数 |
| `gitrelay_rejected_concurrency_total` | counter | 触发并发上限返回 `429` 次数 |
| `gitrelay_rejected_method_total` | counter | 拒绝 `CONNECT` 或非法 HTTP 方法返回 `405` 次数 |
| `gitrelay_uptime_seconds` | gauge | 进程已运行时长（秒） |

## 7. 上线验收

在白名单客户端机器按 [客户端使用指南](client.md) 执行 `./scripts/verify-e2e.sh https://relay.example.com`（若开启可选能力，可附带 `E2E_PRIVATE_REPO`、`E2E_PUSH_REPO`、`E2E_RELEASE_URL` 与 `E2E_ARCHIVE_URL`），确认全部用例通过。同时在非白名单公网机器访问 `https://relay.example.com`，确认连接在反代层被直接断开且 `gitrelay_requests_total` 计数不增加。
