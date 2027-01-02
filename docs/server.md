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

先选择以下任一方式将 `gitrelay` 二进制安装到 `/usr/local/bin/gitrelay`：

- **无 Go 环境（推荐）**：直接从 GitHub Release 下载并校验当前架构的预编译二进制与运维工具包 `gitrelay-ops.tar.gz`（含 `scripts/ops.sh` 与全部 `deploy/*` 模板，无需 `git clone` 或安装 Go）：

```sh
(
  set -eu
  VERSION="v0.2.2"
  case "$(uname -m)" in
    x86_64) ARCH="amd64" ;;
    aarch64) ARCH="arm64" ;;
    *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
  esac
  BIN="gitrelay-linux-${ARCH}"
  OPS_BUNDLE="gitrelay-ops.tar.gz"
  BASE_URL="https://github.com/staryxchen/gitrelay/releases/download/${VERSION}"
  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "${TMP_DIR}"' EXIT

  curl -fsSL -o "${TMP_DIR}/${BIN}" "${BASE_URL}/${BIN}"
  curl -fsSL -o "${TMP_DIR}/${OPS_BUNDLE}" "${BASE_URL}/${OPS_BUNDLE}"
  curl -fsSL -o "${TMP_DIR}/SHA256SUMS" "${BASE_URL}/SHA256SUMS"

  # 优先用 gh 校验 SLSA 来源；无 gh 时用 SHA256SUMS 逐项校验单条记录
  for ASSET in "${BIN}" "${OPS_BUNDLE}"; do
    gh attestation verify "${TMP_DIR}/${ASSET}" --repo staryxchen/gitrelay || (
      cd "${TMP_DIR}" &&
      awk -v asset="${ASSET}" '$2 == asset || $2 == "*" asset { line = $0; n++ } END { if (n == 1) print line; else exit 1 }' SHA256SUMS | sha256sum -c -
    )
  done

  chmod 0755 "${TMP_DIR}/${BIN}"
  "${TMP_DIR}/${BIN}" --version
  install -m 0755 "${TMP_DIR}/${BIN}" /usr/local/bin/gitrelay

  mkdir -p /opt/gitrelay
  tar -xzf "${TMP_DIR}/${OPS_BUNDLE}" -C /opt/gitrelay
)
```

解压后 `/opt/gitrelay/scripts/ops.sh`（可执行）与 `/opt/gitrelay/deploy/` 下的四个配置模板（`gitrelay.service`、`gitrelay.env.example`、`gitrelay.caddy`、`gitrelay.nginx.conf`）即已就绪；后续步骤可在 `/opt/gitrelay` 目录中直接执行 `./scripts/ops.sh` 与引用 `deploy/*`。

`gitrelay-ops.tar.gz` 仅随 `v0.2.2` 及更新正式版本（或 `nightly`）提供；部署前建议在 GitHub Releases 查看最新标签并按需替换示例中的 `VERSION`。

- **本地源码编译**：先在本地按 [AGENTS.md](../AGENTS.md) 编译出 `bin/gitrelay`，上传到 Linux 服务器后执行：

```sh
install -m 0755 gitrelay /usr/local/bin/gitrelay
```

随后安装并启动 `systemd` 服务（无 Go 安装位于 `/opt/gitrelay/deploy/gitrelay.service`，源码仓库位于 `deploy/gitrelay.service`）：

```sh
install -m 0644 /opt/gitrelay/deploy/gitrelay.service /etc/systemd/system/gitrelay.service
systemctl daemon-reload
systemctl enable --now gitrelay
systemctl status gitrelay --no-pager
(
  set --
  if [ -f /etc/gitrelay/gitrelay.env ]; then set -- --env-file /etc/gitrelay/gitrelay.env; fi
  ok=0
  for _ in $(seq 1 20); do
    if /usr/local/bin/gitrelay healthcheck "$@"; then ok=1; break; fi
    sleep 0.5
  done
  [ "$ok" -eq 1 ]
)
```

服务默认监听 `127.0.0.1:8080`，无需额外环境变量即可启动。调整配置可参考 `deploy/gitrelay.env.example` 创建 `/etc/gitrelay/gitrelay.env`，修改后建议先执行 `./scripts/ops.sh check-config`（或 `gitrelay check-config --env-file /etc/gitrelay/gitrelay.env`）校验环境变量语法、未知配置键与跨字段约束（不会绑定 `LISTEN_ADDR` 或影响运行中的服务），确认通过后再执行 `systemctl restart gitrelay`。`deploy/gitrelay.service` 已配置 `RestartPreventExitStatus=78`（`ExecStart` 在绑定端口前校验配置，遇到配置错误输出结构化错误日志并以 `78` / `EX_CONFIG` 退出，由 systemd 直接进入 `failed` 状态，避免 `RestartSec=3s` 无限重启循环）、非 root 动态用户、只读根目录及低配资源上限（`GOMEMLIMIT=128MiB`、`MemoryHigh=128M`、`MemoryMax=192M`、`CPUQuota=100%`、`Nice=5`、`TasksMax=64`）。

## 2. 接入宿主机 Caddy 2

参考 `deploy/gitrelay.caddy`，把站点块追加到 `/etc/caddy/Caddyfile` 末尾：

- 将 `relay.example.com` 换成独立子域名，避免与其他代理混在同一个站点块。
- 将 `<ALLOWED_CLIENT_IP>` 替换为允许访问的固定出口 IP，多个 IP 用空格分隔；站点通过 `handle @allowed { ... } handle { abort }` 实现默认拒绝。
- `/healthz` 和 `/metrics` 对公网返回 `404`，只在本机回环调试查看。
- `log` 块保留 `level ERROR`，并通过 `format filter`（显式 `wrap json` 以同时兼容 Caddy 2.6.x 与 2.7+）删除 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization`、`resp_headers>Set-Cookie` 与 `request>uri`。删除 `request>uri` 可确保开启只读 Git LFS 后，上游 5xx 错误日志也不会落盘 LFS 对象路径或预签名查询参数（与 [2.2 接入宿主机 Nginx](#22-接入宿主机-nginx) 的错误日志约束一致）。
- `flush_interval -1` 必须保留，防止反代缓冲 packfile 或拖慢进度输出。若使用 Nginx，参见 [2.2 接入宿主机 Nginx](#22-接入宿主机-nginx)。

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

### 2.2 接入宿主机 Nginx

若宿主机使用 Nginx 终结 TLS，可参考 `deploy/gitrelay.nginx.conf` 创建独立站点配置（由于模板包含 `http` 上下文指令 `geo`，该文件必须位于 `http` 块内，例如 `/etc/nginx/conf.d/gitrelay.conf`，或 `/etc/nginx/sites-available/gitrelay.conf` 并软链至 `sites-enabled/`）：

- 将 `relay.example.com` 替换为独立子域名，并配置对应的 TLS 证书路径（`ssl_protocols TLSv1.2 TLSv1.3;`）。
- 在 `geo $gitrelay_allowed` 块中保留 `default 0;`，并将 `<ALLOWED_CLIENT_IP> 1;` 替换为允许访问的固定出口 IP 或 CIDR（多个条目可分多行书写）；`server` 块在所有 `location` 之前通过 `if ($gitrelay_allowed = 0) { return 444; }` 直接断开非白名单连接且不返回 HTTP 响应（与 Caddy `handle { abort }` 一致），同时保留上游 `gitrelay` 返回的合法 `403` 响应。
- `/healthz` 和 `/metrics` 通过 `location = /healthz { return 404; }` 与 `location = /metrics { return 404; }` 对公网返回 `404`，仅保留本机回环访问。
- `proxy_set_header Host $http_host;` 必须保留：开启 `ENABLE_LFS=true` 时，`gitrelay` 直接使用请求的 `Host` 改写 LFS batch 响应中的下载链接；使用 `$http_host` 可保留非 `443` 的自定义监听端口，避免客户端拿到回环地址或丢失端口而下载失败。
- `proxy_buffering off;` 与 `proxy_request_buffering off;` 必须保留，避免 Nginx 缓冲大体积 packfile、`git push` 上传流或拖慢 Git 进度输出；同时保持 `proxy_http_version 1.1;`、`proxy_connect_timeout 5s;` 与 `proxy_read_timeout 70s;`。
- `client_max_body_size 128m;` 与默认 `GIT_PUSH_MAX_BYTES=134217728`（128 MiB）对齐；若在 `/etc/gitrelay/gitrelay.env` 中调大 `GIT_PUSH_MAX_BYTES`，需同步提高 `client_max_body_size`，否则大推送会在到达 `gitrelay` 前被 Nginx 以 `413` 拦截。
- 模板通过 `access_log off;` 关闭逐请求访问日志，并使用 `error_log /var/log/nginx/gitrelay.error.log error;`；`error` 级别日志不会记录敏感请求/响应头（`Authorization`、`Cookie`、`Proxy-Authorization`、`Set-Cookie`），但上游超时或连接错误时的 `error` 级别条目仍可能包含带查询参数的 `request` / `upstream` URL（例如预签名 LFS 链接）。若要求上游报错时也完全不落盘查询参数，可改用 `error_log /dev/null crit;`。

修改完成后先校验语法再平滑重载 Nginx：

```sh
nginx -t
systemctl reload nginx
```

在未安装 Caddy 的 Nginx 宿主机上，排查运行状态或切换可选能力时可为 `scripts/ops.sh status` / `scripts/ops.sh feature` 传入 `--skip-caddy-check`，或设置环境变量 `SKIP_CADDY_CHECK=true`（见 [5.1 用 ops.sh 管理可选能力（推荐）](#51-用-opssh-管理可选能力推荐) 与 [6.2 常用排查命令](#62-常用排查命令)）。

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

无 Go 环境的 Linux 服务器推荐直接使用 `scripts/ops.sh` 完成原地升级与回滚：

```sh
# 默认仅升级二进制（保持向后兼容；若 Release 包含 gitrelay-ops.tar.gz 会提示 --with-ops）
./scripts/ops.sh upgrade latest
./scripts/ops.sh upgrade v0.2.2
./scripts/ops.sh upgrade nightly

# 升级二进制并同步更新 ops.sh（可选通过 --templates-dir 暂存新版 deploy/* 参考模板）
./scripts/ops.sh upgrade --with-ops v0.2.2
./scripts/ops.sh upgrade --with-ops --templates-dir /opt/gitrelay/deploy-latest v0.2.2

# 如需回滚到升级前自动备份的 /usr/local/bin/gitrelay.bak
./scripts/ops.sh rollback
```

- `upgrade` 支持传入具体 Release 标签（如 `v0.2.2`、`nightly`）或 `latest`（未指定 `--base-url` 时自动映射到 GitHub 的 `/releases/latest/download`）。所有升级下载默认对 `curl` 施加连接超时 `15` 秒与总超时 `300` 秒，可通过环境变量 `CURL_CONNECT_TIMEOUT` 与 `CURL_MAX_TIME`（正整数秒，且 `CURL_CONNECT_TIMEOUT` 不得大于 `CURL_MAX_TIME`）覆盖。
- `upgrade` 默认只下载 `gitrelay-linux-<arch>` 与 `SHA256SUMS` 并校验单条匹配摘要，对新二进制预检 `--version`，将旧二进制备份为 `/usr/local/bin/gitrelay.bak`，通过同文件系统 `install` + `mv -f` 原子替换（避免运行中进程触发 `ETXTBSY`），重启 `gitrelay` 并按 `/etc/gitrelay/gitrelay.env` 中的回环 `LISTEN_ADDR` 最多轮询 20 次 `healthcheck` 与 `systemctl is-active`。
- 若重启或健康检查失败，默认自动原子回滚到 `/usr/local/bin/gitrelay.bak` 并重新拉起服务，随后以非 `0` 退出码返回（传入 `--no-rollback` 可关闭自动回滚）。路径与下载地址可通过 `--bin`、`--env-file`、`--base-url` 覆盖。
- 传入 `--with-ops` 时，在二进制升级与健康检查成功后，继续下载并校验 `gitrelay-ops.tar.gz` 的单条 `SHA256SUMS` 摘要，拒绝含绝对路径或 `..` 路径穿越的归档条目，解压 `scripts/ops.sh` 到临时目录并用 `bash -n` 校验语法，将旧脚本备份为 `<ops_path>.bak` 后原子替换（目标路径默认取当前脚本真实路径，可通过 `--ops-path PATH` 或环境变量 `OPS_SCRIPT_PATH` 覆盖）。
- `--with-ops` 绝不覆盖 `/etc/systemd/system/`、`/etc/gitrelay/`、`/etc/caddy/` 或 `/etc/nginx/` 中的线上配置；如需查看新版参考模板，可附加 `--templates-dir DIR` 将新版 `deploy/*` 暂存到独立目录手工比对。
- `--with-ops` 依赖 `gitrelay-ops.tar.gz`，仅适用于 `v0.2.2` 及更新正式版本（或 `nightly`）；升级至 `v0.2.2` 之前的版本仅支持不带 `--with-ops` 的纯二进制升级。升级前建议在 GitHub Releases 查看最新标签并替换示例版本号。
- `rollback` 从 `/usr/local/bin/gitrelay.bak` 原子恢复二进制，重启服务并校验 `healthcheck` 与 `systemctl is-active`。

### 4.1 手工步骤（无 ops.sh 或需 `gh attestation` 校验时）

如需在替换前额外使用 GitHub CLI（`gh`）校验 SLSA 构建来源证明，或在不依赖 `ops.sh` 的环境中手工操作：

```sh
(
  set -eu
  VERSION="v0.2.2"
  case "$(uname -m)" in
    x86_64) ARCH="amd64" ;;
    aarch64) ARCH="arm64" ;;
    *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
  esac
  BIN="gitrelay-linux-${ARCH}"
  BASE_URL="https://github.com/staryxchen/gitrelay/releases/download/${VERSION}"
  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "${TMP_DIR}"' EXIT

  curl -fsSL -o "${TMP_DIR}/${BIN}" "${BASE_URL}/${BIN}"
  curl -fsSL -o "${TMP_DIR}/SHA256SUMS" "${BASE_URL}/SHA256SUMS"

  # 优先用 gh 校验 SLSA 来源；无 gh 时用 SHA256SUMS 校验当前架构单条记录
  gh attestation verify "${TMP_DIR}/${BIN}" --repo staryxchen/gitrelay || (
    cd "${TMP_DIR}" &&
    awk -v bin="${BIN}" '$2 == bin || $2 == "*" bin { line = $0; n++ } END { if (n == 1) print line; else exit 1 }' SHA256SUMS | sha256sum -c -
  )

  chmod 0755 "${TMP_DIR}/${BIN}"
  "${TMP_DIR}/${BIN}" --version
  if [ -f /usr/local/bin/gitrelay ]; then
    install -m 0755 /usr/local/bin/gitrelay /usr/local/bin/gitrelay.bak
  fi
  install -m 0755 "${TMP_DIR}/${BIN}" /usr/local/bin/gitrelay.new
  mv -f /usr/local/bin/gitrelay.new /usr/local/bin/gitrelay
  systemctl restart gitrelay
  (
    set --
    if [ -f /etc/gitrelay/gitrelay.env ]; then set -- --env-file /etc/gitrelay/gitrelay.env; fi
    ok=0
    for _ in $(seq 1 20); do
      if /usr/local/bin/gitrelay healthcheck "$@"; then ok=1; break; fi
      sleep 0.5
    done
    [ "$ok" -eq 1 ]
  ) && systemctl is-active --quiet gitrelay
)
```

手工回滚：

```sh
install -m 0755 /usr/local/bin/gitrelay.bak /usr/local/bin/gitrelay.rollback
mv -f /usr/local/bin/gitrelay.rollback /usr/local/bin/gitrelay
systemctl restart gitrelay
(
  set --
  if [ -f /etc/gitrelay/gitrelay.env ]; then set -- --env-file /etc/gitrelay/gitrelay.env; fi
  ok=0
  for _ in $(seq 1 20); do
    if /usr/local/bin/gitrelay healthcheck "$@"; then ok=1; break; fi
    sleep 0.5
  done
  [ "$ok" -eq 1 ]
) && systemctl is-active --quiet gitrelay
```

## 5. 开启可选能力与仓库策略（私密仓库、git push、Release、Archive、Raw、Git LFS、Release 元数据、说明页与仓库黑白名单）

`gitrelay` 默认剥离所有认证头、拒绝 `git-receive-pack` 且拒绝 Release、Archive、Raw、Git LFS 与 Release/Tag 元数据路径，默认开启 `GET /` 纯文本说明页（`ENABLE_LANDING_PAGE=true`），默认放行全部语法合法的 GitHub 仓库（`ALLOWED_REPOS` 与 `BLOCKED_REPOS` 为空），且不在服务端保存任何 GitHub PAT（决策取舍见 [ADR-5](design.md#adr-5-零服务端凭据原则与标准-http-认证透传)、[ADR-9](design.md#adr-9-可选打开-git-push-且重定向保持只读)、[ADR-10](design.md#adr-10-可选开启公开-github-release-资产流式下载加速)、[ADR-11](design.md#adr-11-可选开启公开-github-archive-源码包流式下载加速)、[ADR-12](design.md#adr-12-可选开启只读-git-lfs-代理batch-改写与白名单对象流式下载)、[ADR-13](design.md#adr-13-可选开启公开只读-github-release-与-tag-元数据-api-代理)、[ADR-14](design.md#adr-14-在根路径-get--提供纯文本能力与路由说明页)、[ADR-15](design.md#adr-15-可选开启公开-github-raw-文件流式下载加速) 与 [ADR-16](design.md#adr-16-通过环境变量配置启动期仓库白名单与黑名单allowed_repos--blocked_repos)）。客户端配置见 [客户端使用指南](client.md)。

### 5.1 用 ops.sh 管理可选能力（推荐）

使用 `scripts/ops.sh feature` 查看或切换可选开关，无需手工编辑 `/etc/gitrelay/gitrelay.env`：

```sh
# 查看当前生效的开关与默认值
./scripts/ops.sh feature list

# 开启私密仓库凭据透传（自动按目标站点校验 Caddy 日志脱敏配置）
./scripts/ops.sh feature enable auth-passthrough

# 多站点 Caddyfile 可通过 --site（或环境变量 RELAY_SITE）指定目标站点
./scripts/ops.sh feature enable --site relay.example.com auth-passthrough

# 开启 git push（若尚未开启凭据透传，可附带 --with-auth-passthrough；可选调整推送上限）
./scripts/ops.sh feature enable push --with-auth-passthrough --push-max-bytes 134217728

# 开启公开 Release 资产流式下载（独立于凭据透传，绝不转发 Authorization / Cookie）
./scripts/ops.sh feature enable release-download

# 开启公开 Archive 源码包流式下载（.tar.gz / .zip，独立于凭据透传）
./scripts/ops.sh feature enable archive-download

# 开启公开 Raw 文件流式下载（独立于凭据透传，空查询参数，绝不转发 Authorization / Cookie）
./scripts/ops.sh feature enable raw-download

# 开启只读 Git LFS 代理（独立于凭据透传，公开仓库无需开启 auth-passthrough；自动校验目标站点 Caddy `request>uri` 删除；对象存储下载跳绝不转发 Authorization / Cookie）
./scripts/ops.sh feature enable lfs

# 开启公开只读 Release/Tag 元数据 API（独立于凭据透传，永不转发 Authorization / Cookie）
./scripts/ops.sh feature enable release-metadata

# 关闭默认开启的 GET / 纯文本说明页（恢复返回 400 invalid upstream URL；可用 enable landing-page 重新开启）
./scripts/ops.sh feature disable landing-page
./scripts/ops.sh feature enable landing-page

# 关闭其他可选能力（关闭 auth-passthrough 前需先关闭 push）
./scripts/ops.sh feature disable push
./scripts/ops.sh feature disable auth-passthrough
./scripts/ops.sh feature disable raw-download
./scripts/ops.sh feature disable lfs
./scripts/ops.sh feature disable release-metadata
```

- `feature enable` 与 `feature disable` 在 `flock` 锁保护下原位更新 `/etc/gitrelay/gitrelay.env`（目录不存在时自动创建），保留注释与无关配置，原子替换并保持原文件权限，随后重启 `gitrelay`、轮询 `healthcheck` 并核对 `journalctl` 启动日志中的生效开关。
- 开启 `auth-passthrough`、`push` 或 `lfs` 前，脚本会自动按 `--site`（或环境变量 `RELAY_SITE`）解析目标站点（`Caddyfile` 仅含一个 `@allowed remote_ip` 站点时自动选中；存在多个站点且未指定 `--site` 时直接拒绝），执行 `caddy validate` 与 `caddy adapt`，校验目标站点所属服务器未开启 `"log_credentials": true`，且目标站点映射的全部日志器（`apps.http.servers.*.logs.logger_names`，未显式映射时回退至 `default_logger_name`）均使用 `format filter` 并删除所需字段：`auth-passthrough` 与 `push` 要求删除 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization` 与 `resp_headers>Set-Cookie`；`lfs` 要求删除 `request>uri`（防止上游 5xx 错误日志落盘 LFS 对象路径或预签名查询参数）。若使用 Nginx 等非 Caddy 反代，按 [2.2 接入宿主机 Nginx](#22-接入宿主机-nginx) 确认反代错误日志脱敏后可显式传入 `--skip-caddy-check` 或设置 `SKIP_CADDY_CHECK=true`。
- 依赖与边界校验：`feature enable push` 要求 `ENABLE_AUTH_PASSTHROUGH=true`（已开启或同时传入 `--with-auth-passthrough`）；`feature disable auth-passthrough` 在 `ENABLE_PUSH=true` 时拒绝执行；`--push-max-bytes` 校验范围为 `1` 到 `1073741824`（1 GiB）。

### 5.2 手工核查 Caddy 脱敏与编辑环境变量（回退方案）

如需手工检查 Caddy 日志脱敏配置：

```sh
caddy validate --config /etc/caddy/Caddyfile
caddy adapt --config /etc/caddy/Caddyfile --pretty
```

核对两项关键条件：

- 目标站点所属的 `apps.http.servers.<server>.logs` 未启用 `"log_credentials": true`（避免上游错误写入 `http.log.error` 时泄漏凭据）。
- 目标站点通过 `apps.http.servers.<server>.logs.logger_names`（或未显式映射时的 `default_logger_name`）关联的全部日志器均使用 `format: "filter"`（包含 `wrap: json`），且将 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization`、`resp_headers>Set-Cookie`（开启 `auth-passthrough` / `push` 时必需）以及 `request>uri`（开启 `lfs` 时必需，用于避免上游 5xx 错误日志记录 LFS 对象路径或预签名查询参数；JSON 输出中 `>` 转义为 `\u003e`）全部设为 `delete`。

校验无误后执行 `systemctl reload caddy`（若有 `listener_wrappers` 插件，按第 2 节复查 `ss -tlnp | grep :443`）。随后按需编辑 `/etc/gitrelay/gitrelay.env`（参考 `deploy/gitrelay.env.example`，如设置 `ENABLE_AUTH_PASSTHROUGH=true`、`ENABLE_PUSH=true`、`GIT_PUSH_MAX_BYTES=134217728`、`ENABLE_RELEASE_DOWNLOAD=true`、`ENABLE_ARCHIVE_DOWNLOAD=true`、`ENABLE_RAW_DOWNLOAD=true`、`ENABLE_LFS=true`、`ENABLE_RELEASE_METADATA=true` 或 `ENABLE_LANDING_PAGE=false`）。重启前先用 `gitrelay check-config` 离线预检配置，确认无误再重启服务：

```sh
/usr/local/bin/gitrelay check-config --env-file /etc/gitrelay/gitrelay.env
systemctl restart gitrelay
./scripts/ops.sh status
```

`gitrelay check-config` 不会绑定 `LISTEN_ADDR` 或打开网络套接字：配置合法时向 `stdout` 打印生效的非敏感配置摘要（监听地址、限流/请求体上限、功能开关与仓库策略规则计数）并退出 `0`；存在任意非法配置时按固定顺序向 `stderr` 一次性列出全部出错变量及带引号的原始值并退出 `78`（`EX_CONFIG`；服务启动遇到非法配置同样退出 `78`，文件不可读等运行/IO 错误退出 `1`，CLI 参数错误退出 `2`），便于一次修完再重启。`./scripts/ops.sh check-config` 会以干净环境调用 `gitrelay check-config` 预检配置，`ops.sh feature`、`ops.sh policy`、`ops.sh upgrade` 与 `ops.sh rollback` 也会在替换线上文件或重启服务前自动执行预检。重启后确认 `./scripts/ops.sh status` 输出中的 `[OK] config:` 与 `[OK] features:` 均与预期一致（若宿主机使用 Nginx 等非 Caddy 反代，可传入 `--skip-caddy-check` 或设置 `SKIP_CADDY_CHECK=true`）。

### 5.3 配置仓库白名单与黑名单（`ALLOWED_REPOS` / `BLOCKED_REPOS`）

如需将中继转发范围收敛到指定组织或仓库，或屏蔽个别大流量仓库，推荐使用宿主机运维脚本 `scripts/ops.sh policy` 管理 `/etc/gitrelay/gitrelay.env` 中的 `ALLOWED_REPOS` 与 `BLOCKED_REPOS`：

```sh
# 查看当前生效的仓库访问策略（只读，空值显示为 (empty)）
./scripts/ops.sh policy list

# 添加/移除/清空允许白名单规则（自动小写化、去除可选单个 .git 后缀并去重）
./scripts/ops.sh policy allow-add my-org/*
./scripts/ops.sh policy allow-add golang/go
./scripts/ops.sh policy allow-remove golang/go
./scripts/ops.sh policy allow-clear

# 添加/移除/清空禁止黑名单规则
./scripts/ops.sh policy block-add my-org/huge-assets
./scripts/ops.sh policy block-remove my-org/huge-assets
./scripts/ops.sh policy block-clear
```

`scripts/ops.sh policy` 变更命令会在修改 `/etc/gitrelay/gitrelay.env` 前按与 `gitrelay` 相同的语法规则校验输入（非法规则直接报错退出，不改写配置也不重启服务），通过 `${ENV_FILE}.ops.lock` 加锁并原子替换文件、重启 `gitrelay`、等待 `healthcheck` 通过并校验启动日志中的 `repo_allowlist_enabled`、`repo_blocklist_enabled` 以及规范化策略摘要 `repo_allowlist_sha256`、`repo_blocklist_sha256` 字段（兼容旧版二进制时回退至布尔字段校验）；任一步失败都会自动回滚 env 文件并恢复服务。仓库策略仅由 `gitrelay` 进程内部执行，因此 `policy` 子命令不会检查或改动 Caddy 配置；若磁盘配置已满足目标状态且运行中进程与磁盘一致，直接幂等返回 `unchanged:`；若检测到运行中进程已相对磁盘漂移，则自动重启 `gitrelay`、执行健康检查并核验新启动日志（返回 `reconciled:`）。

也可以手工编辑 `/etc/gitrelay/gitrelay.env` 后重启 `gitrelay`（参考 `deploy/gitrelay.env.example`）：

```sh
# /etc/gitrelay/gitrelay.env
ALLOWED_REPOS=my-org/*,golang/go
BLOCKED_REPOS=my-org/huge-assets
```

- **规则语法与匹配行为**：使用逗号分隔，支持精确仓库（`owner/repo`）与组织通配（`owner/*`），忽略前后空白与空段；匹配大小写不敏感，并自动去除仓库名末尾可选的单个 `.git` 后缀。拒绝 `*/*`、部分通配（如 `my-org/app-*`）或非法字符，格式不合法时服务会在绑定监听端口前直接启动失败。
- **拒绝优先（deny-overrides-allow）**：命中 `BLOCKED_REPOS` 的仓库一律拒绝，即使它同时匹配 `ALLOWED_REPOS`（例如上例中 `my-org/huge-assets` 会被拒绝，而 `my-org/*` 下其余仓库与 `golang/go` 允许访问）。`ALLOWED_REPOS` 为空时默认放行所有未被 `BLOCKED_REPOS` 命中的合法仓库。
- **生效与启动核验**：使用 `scripts/ops.sh policy` 修改时会自动完成重启与启动日志核验；手工修改 `/etc/gitrelay/gitrelay.env` 后可执行 `systemctl restart gitrelay`，随后通过 `./scripts/ops.sh status`（查看 `[OK] repo_policy:` 与 `/metrics` 中的 `rejected_repo_policy`）、启动日志及根路径 `GET /` 能力摘要确认：

```sh
systemctl restart gitrelay
./scripts/ops.sh status
journalctl -u gitrelay -n 20 --no-pager | grep 'service started'
curl -fsS https://relay.example.com/
```

注意 `GET /` 仅展示 `repo_allowlist: enabled|disabled` 与 `repo_blocklist: enabled|disabled` 开关状态，不会对外暴露已配置的具体规则。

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
| `ENABLE_RAW_DOWNLOAD` | `false` | 布尔值，规则同上。开启后放行公开 GitHub Raw 文件流式下载（`GET`/`HEAD`，`raw.githubusercontent.com`、`github.com/.../raw/...` 与直接改写至 `raw.githubusercontent.com` 的 `github.com/.../blob/...`，空查询参数，最多 2 跳隔离跟随，零凭据透传） |
| `ENABLE_LFS` | `false` | 布尔值，规则同上。开启后放行只读 Git LFS 代理（`POST /info/lfs/objects/batch` 仅放行 `operation: "download"` 并改写 `href` 至中继，无条件对 `upload` 返回 `403`；流式代理白名单对象存储 `GET` 下载，对象存储跳零凭据透传；公开仓库无需开启 `ENABLE_AUTH_PASSTHROUGH`） |
| `ENABLE_RELEASE_METADATA` | `false` | 布尔值，规则同上。开启后放行公开只读 `api.github.com` 5 个 Release/Tag 元数据端点（`GET`/`HEAD`，`4 MiB` 流式上限，除无 `Location` 的 `304` 外拒绝全部 `3xx`，零凭据透传，不改写上游 `401`） |
| `ENABLE_LANDING_PAGE` | `true` | 布尔值，规则同上。开启后在 `GET /`（空查询字符串且无请求体）返回预渲染的 `text/plain; charset=utf-8` 能力与路由说明页，受令牌桶限流保护但不占用上游并发槽 `MAX_CONCURRENT`；关闭后 `GET /` 恢复返回 `400 invalid upstream URL` |
| `ALLOWED_REPOS` | 空 | 可选，逗号分隔的允许仓库白名单，支持 `owner/repo` 与 `owner/*`（忽略前后空白与空段，大小写不敏感，自动去除仓库名末尾可选的单个 `.git` 后缀；拒绝 `*/*`、部分通配或非法字符，非法配置启动即失败）。为空时放行所有合法仓库；非空时仅放行匹配仓库 |
| `BLOCKED_REPOS` | 空 | 可选，逗号分隔的禁止仓库黑名单，语法与校验规则同 `ALLOWED_REPOS`。拒绝优先（`BLOCKED_REPOS` 覆盖 `ALLOWED_REPOS`），命中后在拨号上游前返回 `403`（`repository not allowed`），并对 `github.com` 重定向目标执行同源校验（命中时返回 `502`） |

### 6.2 常用排查命令

`scripts/ops.sh status` 一次汇总 `gitrelay` 与 Caddy 的 `systemd` 状态、`gitrelay --version` 二进制版本、`gitrelay check-config` 离线配置校验（`[OK] config:` / `[FAIL] config:`，覆盖数值上限、未知键与跨字段约束）、`/etc/gitrelay/gitrelay.env` 中各可选能力开关状态（`features:`）与仓库访问策略状态（`repo_policy:`，规则不合法时输出 `[WARN]`）、`gitrelay healthcheck`、回环 `/metrics` 摘要（含存在时的推送、Release/Archive/Raw 下载、Git LFS、Release/Tag 元数据与仓库策略拒绝计数，对应 `receive_pack`、`release_downloads`、`archive_downloads`、`raw_downloads`、`lfs_batch`、`lfs_downloads`、`release_metadata`、`rejected_repo_policy`）、`:443` 监听数量、当前白名单，以及最近 `journalctl -u gitrelay` 中的错误与告警条目。任一项 `[FAIL]` 时退出码非 `0`；若宿主机使用 Nginx 等非 Caddy 反代，可传入 `--skip-caddy-check` 或设置 `SKIP_CADDY_CHECK=true` 跳过 Caddy 单元、`:443` 监听与 `Caddyfile` 白名单检查，同时保留全部 `gitrelay` 检查项：

```sh
./scripts/ops.sh status
./scripts/ops.sh status --lines 500
./scripts/ops.sh status --skip-caddy-check
SKIP_CADDY_CHECK=true ./scripts/ops.sh status
```

也可以分别手工查看或预检配置：

```sh
./scripts/ops.sh check-config
/usr/local/bin/gitrelay check-config --env-file /etc/gitrelay/gitrelay.env
systemctl status gitrelay --no-pager
journalctl -u gitrelay -n 50 --no-pager
curl -s http://127.0.0.1:8080/metrics
```

### 6.3 日志字段

服务启动时输出 `service started` JSON 日志，包含 `listen`、`version`、`commit`、`built`、`git_push_max_bytes`、布尔字段 `auth_passthrough`、`push_enabled`、`release_download_enabled`、`archive_download_enabled`、`raw_download_enabled`、`lfs_enabled`、`release_metadata_enabled`、`landing_page_enabled`、`repo_allowlist_enabled`、`repo_blocklist_enabled`，以及规范化策略规则集的 SHA-256 摘要 `repo_allowlist_sha256` 和 `repo_blocklist_sha256`（仅记录摘要，不输出原始仓库名）。

每条请求输出一行 `request` JSON 日志，包含 `method`、`status`、`req_bytes`、`resp_bytes` 和 `duration_ms`。通过路径校验的请求额外记录 `action`（`info_refs`、`upload_pack`、`receive_pack`、`release_download`、`archive_download`、`raw_download`、`lfs_batch`、`lfs_download` 或 `release_metadata`）、`repo`（校验后的 `owner/repo`；`lfs_download` 为对象存储 URL 时不记录 `repo`）与 `upstream_ms`（上游请求耗时毫秒数）。

发生拒绝或失败时附加 `error_kind`。所有日志均不记录 `Authorization`、`Cookie`、原始 URL、查询参数、请求头、Release/Archive/Raw 文件名、LFS 对象路径/改写前后 `href`/预签名查询参数或重定向 `Location`。其中 `feature_disabled` 表示请求命中了结构合法但服务端未开启的可选能力路由（`git push`、公开 Release、公开 Archive、公开 Raw 下载、未开启时的 Git LFS、公开 Release/Tag 元数据 API，或只读 LFS 下的 `operation: "upload"`，响应 `403`），`repo_not_allowed` 表示目标仓库命中 `BLOCKED_REPOS` 或未命中已配置的 `ALLOWED_REPOS`（响应 `403`，其中 LFS batch 路由返回 `application/vnd.git-lfs+json`），`invalid_target` 表示 URL 格式错误或不支持的 GitHub 路径（响应 `400`），`upstream_redirect` 表示未通过重定向校验（响应 `502`，含 `git-receive-pack` 与 LFS 路径上的 `3xx`、Release/Archive/Raw 非白名单跳转，或 `github.com`/`raw.githubusercontent.com` 重定向指向策略外仓库），`upstream_redirect_loop` 表示重定向自环（响应 `502`），`upstream_redirect_limit` 表示 Release/Archive/Raw 跳转超过 2 跳上限（响应 `502`）；校验通过的 `info/refs` 改写或 Release/Archive/Raw 2 跳内跟随不设置 `error_kind`。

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
| `gitrelay_raw_downloads_total` | counter | 公开 Raw 文件流式下载（`GET`/`HEAD`）请求数。未开启 `ENABLE_RAW_DOWNLOAD` 时保持 `0` |
| `gitrelay_lfs_batch_total` | counter | `POST /info/lfs/objects/batch` 请求数。未开启 `ENABLE_LFS` 时保持 `0` |
| `gitrelay_lfs_downloads_total` | counter | Git LFS 白名单对象存储流式下载（`GET`）请求数。未开启 `ENABLE_LFS` 时保持 `0` |
| `gitrelay_release_metadata_requests_total` | counter | 公开只读 Release/Tag 元数据 API（`GET`/`HEAD`）请求数。未开启 `ENABLE_RELEASE_METADATA` 时保持 `0` |
| `gitrelay_active_requests` | gauge | 当前正在处理的请求数 |
| `gitrelay_request_bytes_total` | counter | 上行 `git-upload-pack`、`git-receive-pack` 与 LFS batch 请求体累计字节数 |
| `gitrelay_response_bytes_total` | counter | 下行响应累计字节数 |
| `gitrelay_upstream_errors_total` | counter | 上游失败、5xx、被拒绝的重定向、重定向自环和断流次数。校验通过的 `info/refs` 重定向不计入 |
| `gitrelay_client_aborts_total` | counter | 客户端主动取消或断连次数 |
| `gitrelay_rejected_rate_limit_total` | counter | 触发令牌桶限流返回 `429` 次数 |
| `gitrelay_rejected_concurrency_total` | counter | 触发并发上限返回 `429` 次数 |
| `gitrelay_rejected_method_total` | counter | 拒绝 `CONNECT` 或非法 HTTP 方法返回 `405` 次数 |
| `gitrelay_rejected_repo_policy_total` | counter | 命中 `BLOCKED_REPOS` 或未命中 `ALLOWED_REPOS` 仓库策略返回 `403` 次数 |
| `gitrelay_uptime_seconds` | gauge | 进程已运行时长（秒） |

## 7. 上线验收

在白名单客户端机器按 [客户端使用指南](client.md) 执行 `./scripts/verify-e2e.sh https://relay.example.com`（若服务端同时开启多项可选能力，需一并传入全部已开启能力对应的 `E2E_PRIVATE_REPO`、`E2E_PUSH_REPO`、`E2E_RELEASE_URL`、`E2E_ARCHIVE_URL`、`E2E_RAW_URL`、`E2E_LFS_REPO` 与 `E2E_RELEASE_METADATA_REPO`（可搭配 `E2E_RELEASE_METADATA_TAG` 校验 `/releases/tags/<tag>` 及斜杠/`%2F` 标签），或仅做单项校验时附带 `--skip-disabled-checks`；若服务端设置了 `ENABLE_LANDING_PAGE=false`，需同时传入 `E2E_LANDING_PAGE=false` 或 `--landing-page-disabled`），确认全部用例通过：

```sh
E2E_PRIVATE_REPO=OWNER/PRIVATE_REPO \
E2E_PUSH_REPO=OWNER/PUSH_REPO \
E2E_RELEASE_URL=https://github.com/OWNER/REPO/releases/latest/download/SHA256SUMS \
E2E_ARCHIVE_URL=https://github.com/OWNER/REPO/archive/refs/heads/main.tar.gz \
E2E_RAW_URL=https://raw.githubusercontent.com/OWNER/REPO/main/README.md \
E2E_LFS_REPO=OWNER/LFS_REPO \
E2E_RELEASE_METADATA_REPO=OWNER/REPO \
E2E_RELEASE_METADATA_TAG=v1/sub/v1.0.0 \
  ./scripts/verify-e2e.sh https://relay.example.com
```

同时在非白名单公网机器访问 `https://relay.example.com`，确认连接在反代层被直接断开且 `gitrelay_requests_total` 计数不增加。

若服务端配置了 `ALLOWED_REPOS` 或 `BLOCKED_REPOS` 仓库访问策略，额外按以下清单完成仓库策略验收：

1. **放行与拦截端到端校验（`verify-e2e.sh`）**：当 `ALLOWED_REPOS` 不包含默认测试仓库（`staryxchen/gitrelay` 与 `golang/example`）时，通过 `E2E_REPO`、`E2E_LARGE_REPO`（仅放行单个仓库时改用 `--skip-large`）指定白名单内公开仓库，并传入 `E2E_BLOCKED_REPO`（须与 `E2E_REPO` 不同）同时验证被拦截仓库返回 HTTP `403` 且响应体包含 `repository not allowed`：

```sh
# 指定白名单允许仓库与被拦截仓库（多仓库场景）
E2E_REPO=OWNER/ALLOWED_REPO \
E2E_LARGE_REPO=OWNER/ALLOWED_LARGE_REPO \
E2E_BLOCKED_REPO=OWNER/BLOCKED_REPO \
  ./scripts/verify-e2e.sh https://relay.example.com

# 若白名单仅放行单个公开仓库，可用 --skip-large 跳过大仓库浅克隆
E2E_REPO=OWNER/ALLOWED_REPO \
E2E_BLOCKED_REPO=OWNER/BLOCKED_REPO \
  ./scripts/verify-e2e.sh --skip-large https://relay.example.com
```

2. **服务端日志与回环指标核对**：完成上述拦截探测（或手动执行 `curl -i "https://relay.example.com/https://github.com/OWNER/BLOCKED_REPO.git/info/refs?service=git-upload-pack"` 确认返回 HTTP `403` 与 `repository not allowed`）后，在服务端宿主机核对 `journalctl` 已记录 `error_kind="repo_not_allowed"` 且回环 `/metrics` 中 `gitrelay_rejected_repo_policy_total` 递增：

```sh
# 服务端宿主机：核对日志 error_kind 与回环指标计数
journalctl -u gitrelay -n 20 --no-pager | grep 'repo_not_allowed'
curl -s http://127.0.0.1:8080/metrics | grep gitrelay_rejected_repo_policy_total
```
