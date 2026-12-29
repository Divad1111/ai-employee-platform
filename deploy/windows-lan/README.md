# Windows 局域网工作站接入

适用于 Windows 宿主机运行 Docker Desktop、Caddy 位于 Compose 网络的部署。示例宿主机为 `192.168.4.243/24`。如果部署地址不同，请同步替换主机 IP、网段、HTTPS 证书的地址及网桥地址。

## 两层限制

- Windows Nginx 的 stream 模块在 Docker 转发前检查 TCP 对端。示例只允许本机和 `192.168.4.0/24` 访问 HTTPS 443，只有局域网网卡额外提供 9090。跨网段访问后台、API 和 Webhook 也会受此限制。原 80 端口仍由 Caddy 重定向。
- HTTPS 经 PROXY protocol 传递原始地址，TLS 在 Caddy 终止。控制面只信任 Caddy 写入的转发链。不要把网桥默认网关加进注册白名单，也不要对外发布带 PROXY protocol 的端口。
- 9090 直接透传 TLS。原本机 gRPC 映射和证书验证不变。宿主机上的网关是局域网的来源过滤点，容器内看到的通常是网桥地址。启用系统防火墙时也应限制 443 和 9090 的来源。
- 新工作站需同时满足注册来源限制和一次性令牌验证。注册白名单只在换取证书时检查。已注册设备继续使用双向 TLS，移除注册 IP 不会撤销证书。停用设备须吊销证书。

## 部署和升级

1. 备份部署目录的 `.env`、`docker-compose.yml`、`Caddyfile`。使用支持 `stream` 的独立 Nginx 实例，单独的前缀目录内放置 nginx.exe、nginx.conf 和 logs 目录。用 `nginx.exe -t -p <前缀目录>/ -c nginx.conf` 检查配置。
2. 保留 `AIE_GRPC_BIND_IP=127.0.0.1` 和 `AIE_GRPC_ALLOWED_CIDRS=127.0.0.1/32,::1/128,172.30.20.1/32`。设置 `AIE_PUBLIC_SERVER_URL=https://192.168.4.243`、`AIE_DOMAIN=192.168.4.243`、`AIE_TRUSTED_PROXIES=172.30.20.10/32`、`AIE_ENROLLMENT_LAN=192.168.4.243/24`。最后一项使用主机地址和前缀长度，不能填写网段起始地址。空值表示不启用应用层注册 IP 限制，适用于未配置本功能的原有部署。
3. 将 `caddy-listener.conf` 内容放到 Caddyfile 顶部全局选项块内，和 default_sni 同级。将 Compose 的 gateway 端口映射 `443:443` 替换为 `127.0.0.1:9443:443`。切勿单独更换这两个文件之一。确认控制面容器透传 AIE_ENROLLMENT_LAN。保留网桥网关 172.30.20.1 和 Caddy 静态地址 172.30.20.10。
4. 确认没有运行中的作业，再重建 control-plane、admin-web 和 gateway。启动独立 Nginx 实例。本机的计划任务 `AIEmployee-LAN-Gateway` 在当前用户登录时启动，使用普通权限，工作目录是部署目录下的 lan-gateway。升级时需保留本地端口映射和 Caddy 监听配置。
5. 用现有工作站分别执行 `aew ping --grpc 127.0.0.1:9090` 和 `aew ping --grpc 192.168.4.243:9090`，预期 TLS 与 mTLS 均为 OK。另一台电脑访问 `https://192.168.4.243/api/enrollment/endpoint`，检查 source_ip 是否是这台电脑的地址。若所有设备都显示同一地址，先排查代理，不要放行该共享地址。
6. 回退时先禁用独立网关计划任务并用该实例的前缀和配置执行 `nginx.exe -s quit`，确认端口释放，再一起恢复备份的三个文件并重建上述服务。数据库中的注册来源规则不会因此删除。

## 注册和审计

超级管理员打开「工作站节点 → 注册 IP 白名单」，填写单个 IPv4 或局域网内规范的 CIDR，使用密码和已启用的动态验证码保存。空列表只允许宿主机和回环地址。规则保存在 PostgreSQL 的 security_state 中，保存后立即生效。查询失败时拒绝其他电脑注册。管理变更和被拒绝的来源分别记录为 `enrollment.ip_update` 和 `enrollment.ip_denied`。

新电脑先按部署指南核验并信任本部署的 HTTPS 根证书，再在「接入新工作站」生成一次性令牌，使用页面给出的 HTTPS 注册命令。令牌默认 15 分钟，最长 60 分钟。不要复制其他机器的 .aie 身份目录。本机注册也使用同一个 HTTPS 地址，直接经过 Docker 的 9080 端口无法可靠标识本机来源。
