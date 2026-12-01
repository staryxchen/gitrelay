# 服务器部署（systemd 与 Caddy）

`gitrelay` 不内置登录鉴权，强制只监听本机回环地址。公网访问控制必须在前端反向代理或防火墙完成，例如固定源 IP 白名单、mTLS 客户端证书或私网组网。不要把 `127.0.0.1:8080` 无保护地暴露到公网。

## 0. 安装 Caddy（可选）

如果服务器已经在 80 和 443 端口运行了 Caddy 或 Nginx，跳过本节。

Debian 和 Ubuntu 可通过官方软件源安装 Caddy 2：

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

先在本地按 [AGENTS.md](../AGENTS.md) 编译出 `bin/gitrelay`，连同 `deploy/gitrelay.service` 上传到 Linux 服务器后执行。没有 Go 环境的服务器可先执行[第 5 节](#5-从-github-release-校验并升级)的步骤 1 至 4 将预编译二进制校验并安装到 `/usr/local/bin/gitrelay`（随后执行 `rm -rf "${TMP_DIR}"` 清理临时目录），再跳过下面第一行，直接安装 `gitrelay.service` 并启用服务：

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

服务默认监听 `127.0.0.1:8080`，不需要任何环境变量就能启动。如果需要调整限流或监听端口，参考 `deploy/gitrelay.env.example` 创建 `/etc/gitrelay/gitrelay.env`，然后执行 `systemctl restart gitrelay`。

`deploy/gitrelay.service` 已配置非 root 动态用户、只读根目录和低配资源上限（`GOMEMLIMIT=128MiB`、`MemoryHigh=128M`、`MemoryMax=192M`、`CPUQuota=100%`、`Nice=5`、`TasksMax=64`）。

## 2. 接入宿主机 Caddy 2

参考 `deploy/gitrelay.caddy`，把站点块追加到 `/etc/caddy/Caddyfile` 末尾：

- 将 `relay.example.com` 换成你自己的域名或子域名。建议独立子域名，不要和其他代理混在同一个站点块里。
- 将 `<ALLOWED_CLIENT_IP>` 替换为允许访问的固定出口 IP，多个 IP 用空格分隔。
- 站点块用 `handle @allowed { ... } handle { abort }` 实现默认拒绝，非白名单 IP 会被直接断开。
- `/healthz` 和 `/metrics` 对公网返回 `404`，只在本机调试查看。
- `log` 块保持 `level ERROR`，并通过 `format filter` 删除 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization` 与 `resp_headers>Set-Cookie`，防止错误日志记录客户端凭据。
- `flush_interval -1` 必须保留，防止反代缓冲大仓库 packfile 或拖慢 Git 进度输出。如果前端用的是 Nginx，对应设置 `proxy_buffering off;` 并用 `allow <IP>; deny all;` 限制来源 IP。

改完后先备份并校验，不要直接重启线上 Caddy：

```sh
cp /etc/caddy/Caddyfile /etc/caddy/Caddyfile.bak
caddy validate --config /etc/caddy/Caddyfile
systemctl reload caddy
```

如果线上 `/etc/caddy/Caddyfile` 原本写了自定义的 `:80` 重定向块，重载前用 `caddy adapt --config /etc/caddy/Caddyfile --pretty` 确认新域名的路由和证书策略正常。

如果宿主机 Caddy 安装了第三方 `listener_wrappers` 插件，热重载后检查 443 端口监听数量：

```sh
ss -tlnp | grep :443
```

正常情况下 `:443` 只应有一条监听记录。如果同一个 Caddy 进程同时出现多条 `*:443` 监听，说明热重载未释放旧套接字，新旧配置会在 `SO_REUSEPORT` 下随机分流，导致新域名 TLS 握手偶发 `tlsv1 alert internal error`（`no certificate available`）。确认 `caddy validate` 通过且现有插件状态已持久化到磁盘后，执行一次 `systemctl restart caddy` 清理旧套接字，再复查 `ss -tlnp | grep :443`。

## 3. 限制 journald 日志容量（建议）

`gitrelay` 与宿主机 Caddy 都通过标准输出把日志交给 `systemd-journald`。系统默认按根分区容量的 10% 且封顶 4 GiB 轮转，小容量 VPS 建议显式收紧上限：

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

## 4. 验收

在白名单机器上可以直接运行仓库自带的端到端校验脚本，一次性验证克隆（不带 `.git` / 带 `.git` / 浅克隆）、`/healthz` 与 `/metrics` 隐藏、`CONNECT` 与归档下载拒绝，以及 `git push` 只读边界：

```sh
./scripts/verify-e2e.sh https://relay.example.com
```

服务端按第 6 节或第 7 节开启可选能力后，可以通过以下两个环境变量扩展同一份校验脚本（均填写不带 `.git` 后缀的 `OWNER/REPO`；脚本不读取 PAT 环境变量，复用本机已有 `credential.helper` 并固定 `GIT_TERMINAL_PROMPT=0`）：

- `E2E_PRIVATE_REPO=OWNER/REPO`：验证私密仓库链路。脚本会先发起一次无凭据请求，确认返回 `401` 与 `WWW-Authenticate`，再执行浅克隆与 `fetch --prune`；未设置 `E2E_PUSH_REPO` 时还会验证推送被只读边界拒绝。
- `E2E_PUSH_REPO=OWNER/REPO`：验证 `git push` 链路，必须与公开只读仓库 `E2E_REPO` 不同（可与 `E2E_PRIVATE_REPO` 指向同一个可写私密测试仓库，也可分开指定）。脚本会克隆目标仓库、提交一次临时空提交、推送临时分支 `refs/heads/gitrelay-e2e-<随机后缀>`、拉取确认分支存在并删除该分支。设置该变量后，脚本会跳过只读推送拒绝检查，仅向 `E2E_PUSH_REPO` 发送 `git-receive-pack`。

```sh
E2E_PRIVATE_REPO=OWNER/REPO ./scripts/verify-e2e.sh https://relay.example.com
E2E_PUSH_REPO=OWNER/REPO ./scripts/verify-e2e.sh https://relay.example.com
```

也可以手动分步测试克隆，确认不带 `.git` 和带 `.git` 都能正常工作：

```sh
git clone https://relay.example.com/https://github.com/OWNER/REPO
git -C REPO fetch --prune
```

同时确认三项安全边界：

- 白名单机器访问 `https://relay.example.com/healthz` 和 `https://relay.example.com/metrics` 返回 `404`。
- 非白名单公网 IP 连接 `https://relay.example.com` 被直接断开。
- 默认配置下尝试 `git push` 被拒绝。

## 5. 从 GitHub Release 校验并升级

已按第 1 节安装 `gitrelay.service` 的无 Go 环境 Linux 服务器，可直接下载 GitHub Release 构建的静态二进制完成原地升级。

1. 指定目标版本 `VERSION`（正式版填 `v0.1.0` 等标签，每日构建填 `nightly`），映射当前机器架构，并将二进制与 `SHA256SUMS` 下载到独立临时目录：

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

2. `SHA256SUMS` 同时包含 `amd64` 与 `arm64` 条目。用 `awk` 精确提取当前架构单行后交给 `sha256sum -c -` 校验，缺失、重复或字节损坏都会返回非零退出码：

```sh
(
  cd "${TMP_DIR}" &&
  awk -v bin="${BIN}" '$2 == bin || $2 == "*" bin { line = $0; n++ } END { if (n == 1) print line; else exit 1 }' SHA256SUMS | sha256sum -c -
)
```

3. 升级前不要对线上旧二进制执行 `/usr/local/bin/gitrelay --version`，早期版本未实现 `--version` 参数，直接运行会尝试启动服务。只对刚通过校验的新二进制赋予执行权限并预检版本输出：

```sh
chmod 0755 "${TMP_DIR}/${BIN}"
"${TMP_DIR}/${BIN}" --version
```

4. 若旧二进制已存在，先备份为 `/usr/local/bin/gitrelay.bak`。随后用 `install` 写入同目录临时文件 `/usr/local/bin/gitrelay.new`，再用 `mv -f` 在同一文件系统内原子替换 `/usr/local/bin/gitrelay`，避免直接覆盖运行中进程触发 `ETXTBSY` 或留下半写文件：

```sh
if [ -f /usr/local/bin/gitrelay ]; then
  install -m 0755 /usr/local/bin/gitrelay /usr/local/bin/gitrelay.bak
fi
install -m 0755 "${TMP_DIR}/${BIN}" /usr/local/bin/gitrelay.new
mv -f /usr/local/bin/gitrelay.new /usr/local/bin/gitrelay
```

5. `gitrelay.service` 使用 `Type=simple`，`systemctl restart gitrelay` 会在进程完成监听端口绑定前返回。若存在 `/etc/gitrelay/gitrelay.env`，子 shell 会先加载其中的自定义 `LISTEN_ADDR`。重启服务，核对生效版本并轮询回环健康检查，确认进程存活后再清理临时目录：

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

6. 如果升级后验证失败，用备份文件原子回滚并重启服务：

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

## 6. 访问私密仓库（可选）

`gitrelay` 默认剥离一切认证头，也不在服务端保存任何 GitHub PAT。如果需要通过中继克隆或拉取私密仓库，必须在服务端显式开启 `ENABLE_AUTH_PASSTHROUGH=true`，并确认宿主机 Caddy 已启用敏感头日志脱敏。只打开这个开关时，`git push` 仍返回 `400`。要转发推送，继续按第 7 节设置 `ENABLE_PUSH=true`。拉取私密仓库时，建议为客户端创建仅勾选目标仓库 `Contents: Read-only` 权限的 Fine-grained PAT。

### 6.1 核查宿主机 Caddy 日志脱敏并重载

开启凭据透传前，先确认 `/etc/caddy/Caddyfile` 中 `relay.example.com` 的 `log` 块已包含 `deploy/gitrelay.caddy` 中的 `format filter` 规则。重载前后执行以下命令校验语法与适配后的 JSON 配置：

```sh
caddy validate --config /etc/caddy/Caddyfile
caddy adapt --config /etc/caddy/Caddyfile --pretty
```

在 `caddy adapt` 输出的 JSON 中核对两项内容：

- 全局 `apps.http.servers` 未启用 `"log_credentials": true`。此项不可省略：站点块内的 `format filter` 只作用于 `http.log.access`，而 `reverse_proxy` 连接后端失败（如 `gitrelay` 重启期间触发 `502`）还会向默认 logger 写入 `http.log.error`，该通道依赖 `log_credentials` 保持关闭将 `Authorization` 与 `Cookie` 替换为 `REDACTED`。
- 站点日志编码器包含 `filter` 规则，且将 `request>headers>Authorization`、`request>headers>Cookie`、`request>headers>Proxy-Authorization` 与 `resp_headers>Set-Cookie`（JSON 输出中 `>` 会转义为 `\u003e`）全部设为 `delete`。

确认无误后热重载 Caddy，并复查配置与运行状态：

```sh
systemctl reload caddy
caddy validate --config /etc/caddy/Caddyfile
systemctl is-active --quiet caddy
```

### 6.2 开启 `ENABLE_AUTH_PASSTHROUGH` 并核对启动日志

在 `/etc/gitrelay/gitrelay.env` 中写入 `ENABLE_AUTH_PASSTHROUGH=true`，重启 `gitrelay` 并检查启动日志：

```sh
mkdir -p /etc/gitrelay
touch /etc/gitrelay/gitrelay.env
if grep -q '^ENABLE_AUTH_PASSTHROUGH=' /etc/gitrelay/gitrelay.env; then
  sed -i 's/^ENABLE_AUTH_PASSTHROUGH=.*/ENABLE_AUTH_PASSTHROUGH=true/' /etc/gitrelay/gitrelay.env
else
  echo 'ENABLE_AUTH_PASSTHROUGH=true' >> /etc/gitrelay/gitrelay.env
fi
systemctl restart gitrelay
journalctl -u gitrelay -n 20 --no-pager | grep '"auth_passthrough":true'
```

看到 `service started` 日志包含 `"auth_passthrough":true` 即表示透传已生效。

### 6.3 配置客户端 `credential.helper` 与拉取私密仓库

私密仓库的克隆和增量拉取命令与公开仓库一致：

```sh
git clone https://relay.example.com/https://github.com/OWNER/PRIVATE_REPO
git -C PRIVATE_REPO fetch --prune
```

注意 `git` 按外层 HTTP 站点索引凭据，调用 `credential.helper` 时传入的 `host` 是 `relay.example.com`，而不是 `github.com`。首次未携带凭据请求私密仓库时，GitHub 返回 `401` 与 `WWW-Authenticate`，`gitrelay` 原样传回该质询以触发本地 `credential.helper`。可按使用场景选择以下任一配置方式：

- **桌面端或交互式凭据辅助器**：为 `https://relay.example.com` 绑定系统钥匙串或内存缓存辅助器（如 macOS 的 `osxkeychain`、Windows 的 `manager`、Linux 的 `libsecret` 或 `cache`）。首次 `git clone` 弹出提示时，用户名填 `x-access-token`，密码填只读 Fine-grained PAT：

```sh
git config --global credential.https://relay.example.com.helper cache
git clone https://relay.example.com/https://github.com/OWNER/PRIVATE_REPO
```

- **复用本地 `gh` CLI 登录态**：因为 `git` 查询的 `host` 为 `relay.example.com`，而 `gh auth login` 默认将令牌保存在 `github.com` 名下，直接执行 `git config --global credential.https://relay.example.com.helper '!gh auth git-credential'` 会因主机名不匹配而查不到凭据。可通过内联函数将查询主机指定为 `github.com` 后交给 `gh auth git-credential`，并只保留 `username=` 与 `password=` 行（避免输出中的 `host=github.com` 覆盖外层中继域名）：

```sh
git config --global credential.https://relay.example.com.helper \
  '!f() { [ "$1" = get ] && printf "%s\n" protocol=https host=github.com "" | gh auth git-credential get | grep -E "^(username|password)="; }; f'
```

- **CI 或脚本无交互内存辅助器**：通过 `GIT_TERMINAL_PROMPT=0` 禁用终端交互提示，并用单次 `-c` 内存辅助器从环境变量读取只读 PAT。保持 `-c` 参数使用单引号包裹，避免令牌在命令行参数中展开，也不会把 PAT 写入 `.git/config` 或磁盘文件：

```sh
export GITHUB_PAT="<READONLY_PAT>"
GIT_TERMINAL_PROMPT=0 git \
  -c 'credential.https://relay.example.com.helper=!f() { [ "$1" = get ] && printf "%s\n" "username=x-access-token" "password=${GITHUB_PAT}"; }; f' \
  clone https://relay.example.com/https://github.com/OWNER/PRIVATE_REPO
```

不要将明文 PAT 写入外层地址（`https://user:<PAT>@relay.example.com/...`）或全局 `http.extraHeader`，否则凭据会落盘到本地 `.git/config` 或误发给其他仓库。内层 URL 内嵌凭据、路径前缀携带 Token、自定义请求头与服务端常驻 PAT 均不受支持，具体取舍见 [架构设计与核心取舍（ADR-5）](design.md#adr-5-零服务端凭据原则与标准-http-认证透传)。

配置完成后，可按[第 4 节](#4-验收)使用 `E2E_PRIVATE_REPO` 验收私密仓库链路：

```sh
E2E_PRIVATE_REPO=OWNER/REPO ./scripts/verify-e2e.sh https://relay.example.com
```

## 7. 开启 git push（可选）

`gitrelay` 默认拒绝 `git-receive-pack`。只有 `ENABLE_AUTH_PASSTHROUGH=true` 且 `ENABLE_PUSH=true` 时才转发 `git push`。`ENABLE_PUSH=true` 但认证透传未打开时，进程拒绝启动，日志包含 `ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true`。

推送请求体使用 `GIT_PUSH_MAX_BYTES`，默认 `134217728`（128 MiB），最大 1 GiB。超限请求返回 `413`。服务按块转发，不把整个请求体读进内存。

### 7.1 确认 Caddy 已脱敏

先完成第 6.1 节。确认 `log_credentials` 保持关闭，并且 `Authorization`、`Cookie`、`Proxy-Authorization`、`Set-Cookie` 会被删除。未完成这一步时，不要打开推送。

### 7.2 写入环境变量并核对启动日志

在 `/etc/gitrelay/gitrelay.env` 中设置下面三项。`GIT_PUSH_MAX_BYTES` 可以不写，不写时使用默认 128 MiB。

```sh
mkdir -p /etc/gitrelay
touch /etc/gitrelay/gitrelay.env
grep -q '^ENABLE_AUTH_PASSTHROUGH=' /etc/gitrelay/gitrelay.env || echo 'ENABLE_AUTH_PASSTHROUGH=true' >> /etc/gitrelay/gitrelay.env
grep -q '^ENABLE_PUSH=' /etc/gitrelay/gitrelay.env || echo 'ENABLE_PUSH=true' >> /etc/gitrelay/gitrelay.env
grep -q '^GIT_PUSH_MAX_BYTES=' /etc/gitrelay/gitrelay.env || echo 'GIT_PUSH_MAX_BYTES=134217728' >> /etc/gitrelay/gitrelay.env
sed -i 's/^ENABLE_AUTH_PASSTHROUGH=.*/ENABLE_AUTH_PASSTHROUGH=true/' /etc/gitrelay/gitrelay.env
sed -i 's/^ENABLE_PUSH=.*/ENABLE_PUSH=true/' /etc/gitrelay/gitrelay.env
systemctl restart gitrelay
journalctl -u gitrelay -n 20 --no-pager | grep '"auth_passthrough":true' | grep '"push_enabled":true'
```

`service started` 应同时包含 `"auth_passthrough":true` 和 `"push_enabled":true`。

### 7.3 客户端 PAT 与推送

凭据辅助器的配法与第 6.3 节相同。`git` 查询的主机名是 `relay.example.com`。Fine-grained PAT 只勾选目标仓库的 `Contents: Read and write`。不要在服务端保存 PAT。

```sh
git clone https://relay.example.com/https://github.com/OWNER/REPO
git -C REPO push
```

配置完成后，可按[第 4 节](#4-验收)使用 `E2E_PUSH_REPO` 验收推送与临时分支清理（需与公开只读仓库 `E2E_REPO` 不同）：

```sh
E2E_PUSH_REPO=OWNER/REPO ./scripts/verify-e2e.sh https://relay.example.com
```

取舍见 [ADR-9](design.md#adr-9-可选打开-git-push-且重定向保持只读)。
