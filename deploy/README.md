# AI Employee Platform 部署指南

完整步骤见 [安装与部署手册](../docs/DEPLOYMENT_GUIDE.md)，全部环境变量及 Windows/macOS/Linux/群晖密钥生成方法见 [.env 配置手册](../docs/ENV_CONFIGURATION.md)。安全加固前的已有部署先按 [旧数据与密钥迁移说明](../docs/SECURITY_HARDENING_2026-10-25.md#已有数据先迁移密钥不能直接替换变量) 升级，不要重新生成 `.env` 或直接替换加密密钥。

## 首次安装配置

部署目录需要 `docker-compose.yml`、`.env`，使用内置 HTTPS 网关时还需要 `Caddyfile`。模板中的镜像、域名、随机密码和三组独立密钥必须配置，不能只复制模板后按原样启动。

在线部署需要 Node.js 22 或更高版本、Cosign、Docker Compose 和同一版本的 `verify-images.mjs`。将 GitHub Release 中的 `images.json` 与 `images.sigstore.json` 放到 `deploy` 目录。首次安装先核对目标仓库、工作流及版本标签，按实际发布版本替换 `vX.Y.Z`，保留仓库名的大小写。

```bash
cd deploy
IDENTITY='https://github.com/Divad1111/ai-employee-platform/.github/workflows/docker-publish.yml@refs/tags/vX.Y.Z'
node verify-images.mjs --identity "$IDENTITY" --show

# 首次安装时将下面两个占位符分别替换为上一步输出的完整镜像引用
sh ./generate-env.sh --domain employee.example.com \
  --server-image '<AIE_CONTROL_PLANE_IMAGE 的值>' \
  --admin-image '<AIE_ADMIN_IMAGE 的值>'
```

其余三个依赖镜像留空时使用配套 Compose 文件内的固定摘要。已有部署保留原有密钥，只更新镜像配置。通过分支手动发布时，身份末尾应为实际工作流的 `@refs/heads/分支名`，优先选用独立的版本标签。

Windows 使用内置 PowerShell 运行 `generate-env.ps1 -Domain ... -ServerImage ... -AdminImage ...`，无需 Python 或 OpenSSL，完整 PowerShell/CMD 命令见配置手册。两个原生脚本都不覆盖已有 `.env`，保留配置间空行；Shell 新文件权限为 0600，Windows 设置专用 ACL。数据库密码生产至少 20 字符；`AIE_SECRET_MASTER_KEY`、`AIE_BACKUP_MASTER_KEY`、`AIE_SETUP_TOKEN` 各至少 32 字符且不得复用。生成器统一生成独立的 64 字符随机文本。

## HTTPS 与远程工作站

`AIE_PUBLIC_SERVER_URL` 只声明客户端的 HTTPS 地址，不创建监听或签发证书；`AIE_HTTP_PORT` / `AIE_ADMIN_PORT` 是回环 HTTP 后端。

- **内置 Caddy**：配置 `AIE_DOMAIN`、`AIE_PUBLIC_SERVER_URL`，确认宿主机 80/443 可用，在线验签启动时加 `--public`，本地 Compose 使用 `--profile public`。公网域名需正确 DNS/证书验证条件；内网 IP 使用本地 CA，客户端需安装根证书，详见完整手册。
- **已有 HTTPS 代理**：不启动 gateway。将 `/api/*`、`/mcp` 转发至回环 API 端口，其余路径转发至回环 Admin 端口；保留 Host、正确覆盖转发头，并按真实代理来源配置 `AIE_TRUSTED_PROXIES`。不同宿主机上的代理不能直接访问这些回环端口。
- **Windows 同时保留本机及局域网入口**：参见 [局域网工作站接入与注册 IP 白名单](windows-lan/README.md)。如果 Docker 转发会隐藏客户端地址，请在宿主机过滤来源，使用受信任的网关传递真实 IP。
- **远程工作站**：默认 `AIE_GRPC_BIND_IP=127.0.0.1` 只允许本机连接。改成服务器内网 IP 时，必须同时设置 `AIE_GRPC_ALLOWED_CIDRS`，例如 `192.168.4.0/24`，并在宿主机防火墙中只允许这些工作站来源访问 9090。控制面进程会在 TLS 握手前丢弃其他来源，HTTPS gateway 不代理 gRPC。

控制面会校验实际 TCP 来源。NAT 或代理隐藏来源时，在转发前限制来源，不要把共享代理地址作为全部工作站的放行依据。非回环绑定缺少允许网段时启动失败。工作站按连接地址校验证书 SAN，默认涵盖公共 URL 的主机、具体绑定 IP 和本机地址。使用独立域名时加设 `AIE_GRPC_CERT_HOST=grpc.example.com`，重建控制面后再升级工作站。

例如以下是网络配置片段，镜像和密钥配置仍须保留：

```env
AIE_HTTP_PORT=9080
AIE_ADMIN_PORT=9088
AIE_GRPC_PORT=9090
AIE_GRPC_ALLOWED_CIDRS=192.168.4.0/24
AIE_GRPC_BIND_IP=192.168.4.243
AIE_ENV=production
AIE_SEED_DEMO=0
AIE_PUBLIC_SERVER_URL=https://192.168.4.243
AIE_DOMAIN=192.168.4.243
```

这里 HTTPS 仍是 **443**，不是 9080/9088。非默认 HTTPS 端口须同步修改实际网关监听与 `AIE_PUBLIC_SERVER_URL`。

## 启动与首次初始化

在线镜像部署，使用内置网关：

```bash
node verify-images.mjs --identity "$IDENTITY" --up --public
docker compose --profile public ps -a
```

验签脚本按服务核对镜像摘要，并检查每个镜像在 amd64 和 arm64 上的 SPDX 组件清单。签名来自项目发布工作流，覆盖整个清单。第三方镜像没有单独验证上游厂商签名。固定摘要后，安全更新需要主动更新摘要并重新发布。直接运行 Compose 会跳过验签。已有 HTTPS 代理时省略 `--public`。

源码构建或离线导入时，生成配置需显式添加 `--allow-mutable-tags`（PowerShell 用 `-AllowMutableTags`）。这两种方式不使用在线发布清单。源码构建需将业务镜像引用设为本地构建标签，并使用覆盖文件：

```bash
docker compose -f docker-compose.yml -f docker-compose.build.yml --profile public up --build -d
```

群晖项目需保留同目录 Compose、私密 `.env` 与 `Caddyfile`；界面未启用 `public` profile 时普通“启动项目”不会启动网关，可通过 SSH 执行带 profile 的命令或使用已有代理。

通过实际 HTTPS 地址访问 `/setup`，输入 `AIE_SETUP_TOKEN` 创建管理员，再前往审批中心完成 TOTP 绑定。管理员随后可在工作站页生成默认 15 分钟、最长 60 分钟的一次性令牌，注册命令使用 HTTPS，不带已移除的 `--grpc-target` 参数。

## Caddyfile 挂载失败

如果 gateway 启动报 `not a directory` / `Are you trying to mount a directory onto a file`，先检查 **Compose 文件所在目录** 的 `Caddyfile`。相对挂载路径以 Compose 文件目录为基准，与运行命令时的当前目录无关。例如从 `D:\docker_image\images` 使用 `-f ..\ai-employee-platform\docker-compose.yml`，实际需要的是 `D:\docker_image\ai-employee-platform\Caddyfile`。

旧版短格式挂载会在源文件不存在时自动创建同名目录，导致目录无法挂到容器内的文件。新版配置使用 `bind.create_host_path: false`，缺少文件时直接失败；已经生成的目录仍需处理。参见 [Docker Compose 挂载说明](https://docs.docker.com/reference/compose-file/services/#volumes)。

先将同名目录改名保留，再把仓库中的 `deploy/Caddyfile` 复制到部署目录，文件名必须是 `Caddyfile`（没有 `.txt` 后缀）。保留现有 `.env`、数据目录和卷。PowerShell 可在部署目录确认并仅重建网关：

```powershell
Test-Path -LiteralPath .\Caddyfile -PathType Leaf # 应返回 True
docker compose --profile public up -d --no-deps --force-recreate gateway
docker compose --profile public ps -a gateway
docker compose logs --tail=50 gateway
```

内网 IP 经 Docker 端口映射访问时，客户端可能不发送 SNI，容器看到的本地 IP 又与证书 IP 不同。模板通过 `default_sni {$AIE_DOMAIN}` 为这类连接选择部署地址的证书，参见 [Caddy 默认 SNI 配置](https://caddyserver.com/docs/caddyfile/options#default-sni)。客户端仍需信任 Caddy 的本地 CA，步骤见完整部署手册。

## 离线镜像导入

Docker 可直接读取 gzip 镜像归档，无需先解压。服务器 Bash / SSH 终端中每个通配符只匹配一个文件时可直接执行：

```bash
docker load -i control-plane-dsm-*-amd64.tar.gz
docker load -i admin-dsm-*-amd64.tar.gz
```

ARM64 使用对应包；多版本目录填写完整文件名，或逐文件循环导入，不能将多个归档作为一次 `docker load -i` 的参数。PowerShell 使用实际完整文件名。

当前包内标签为 `aie-control-plane:latest`、`aie-admin:latest`，归档文件名版本不会自动成为镜像标签。核验 Release 的 `SHA256SUMS.txt`，导入后打版本标签，并让 `.env` 中业务镜像引用与实际标签一致。两份业务镜像不含 PostgreSQL、BusyBox、Caddy，完全离线时也需预先导入这些依赖。完整步骤见 [离线部署](../docs/DEPLOYMENT_GUIDE.md#方式-b下载-github-releases-离线镜像包无外网服务器--群晖-dsm-导入推荐)。

## 服务端口

| 服务 | 容器端口 | 默认宿主机绑定 | 用途 |
| --- | --- | --- | --- |
| HTTPS gateway（`public`） | 80 / 443 | 所有网卡 80 / 443 | HTTPS 入口；80 用于跳转/证书验证 |
| Admin Web | 80 | `127.0.0.1:8088` | 经 HTTPS 网关访问 |
| Control Plane HTTP | 8080 | `127.0.0.1:8080` | 网关转发 API/SSE/MCP |
| Control Plane gRPC | 9090 | `127.0.0.1:9090` | 显式配置内网绑定后允许工作站连接 |
| PostgreSQL | 5432 | 不发布 | 仅容器内网 |

## 更新与维护

升级前备份数据库、`data/server`、`.env` 和网关卷；保留数据库密码、CA、Secret/备份主密钥。在线部署将业务镜像改成新版本签名清单中的摘要，更新上面的 IDENTITY 后再拉取重建；离线先导入、打版本标签、更新镜像引用，再重建，无需在线 `pull`。旧安全版本升级先完成上文链接的迁移，数据库自动迁移不会替你轮换密码和加密密钥。

```bash
# 内置网关在线部署；已有代理省略 --profile public
node verify-images.mjs --identity "$IDENTITY" --up --public
docker compose logs --tail=100 migrate control-plane gateway

# 在 deploy 目录查看迁移状态和转储数据库
docker compose run --rm migrate -dir /migrations status
docker compose exec -T postgres sh -c 'pg_dumpall -c -U "$POSTGRES_USER"' > aie-db.sql
```

数据库转储不包含 Vault、CA、`.env`、备份主密钥或网关卷。冷备份需先停止写入，再保存实际数据目录和卷；Caddy 数据在 `gateway_data` / `gateway_config`，不要用 `down -v` 删除。

## 2026-11-08 安全升级

升级控制面、Admin 与工作站前请阅读 [安全修复及迁移说明](../docs/SECURITY_FIXES_2026-11-08.md)。本次涉及 Cookie 会话、员工专属工作目录、生产工作站租户隔离、管理权限和远端 TLS 要求。
