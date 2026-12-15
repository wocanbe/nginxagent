# 运维手册

日常操作、变更生效路径和故障排查。

## 变更后的生效方式

| 改了什么 | 怎么生效 |
|---|---|
| 站点配置（`config/sites-*`、`config/conf.d/`） | nginx-ui 里点重载，或 `curl -X POST .../api/v1/reload?token=$TOKEN` |
| 主配置 `config/nginx.conf` 里的 `http {}` 级指令 | 同上，reload 即可 |
| 监听端口、`user`、`worker_processes` 等只能在主上下文改的指令 | reload 也能生效，但进程级异常建议直接 restart |
| 证书文件 | reload |
| `www/` 里的静态文件 | 立即生效，无需 reload |
| `compose.yaml`、环境变量 | `docker compose up -d`（会按需重建容器） |
| agent 二进制 | `docker compose up -d --force-recreate nginx`（见下） |

## 发布静态站点

```bash
# 本地打包
zip -r web1.zip ./dist

# 服务器上解压到发布根
mkdir -p www/web1 && unzip -o web1.zip -d www/web1
```

访问前需要先在 nginx-ui 里建好该域名（或建一条泛域名站点，见 `docs/nginx-ui.md`）。目录名就是子域名前缀。

需要 `/api` 反代、HTTPS、访问认证时，在 nginx-ui 里单独建站，静态部分仍指向 `/usr/share/nginx/html/web1`。

## 修改配置的安全流程

1. `nginx -t`（UI 保存时会自动做，或调 `/api/v1/config/test`）
2. `ok=true` 才 reload
3. 失败就修文件，不要强行 reload

agent 不会在配置非法时自动 reload；但如果你手工改了文件又直接 restart 容器，nginx 会启动失败并退出，此时 agent 会按退避策略反复尝试拉起 —— 表现为 `docker logs mynginx` 循环报 `[emerg]`。修好配置后 agent 下一轮就会成功，不必手动干预。

## 升级 agent

二进制是只读单文件挂载，替换文件后必须重建容器（单文件 bind mount 绑定的是旧 inode，`restart` 看不到新文件）。

用 Release 产物直接替换：

```bash
tar -xzf nginxagent_0.0.1_linux_amd64.tar.gz
cp nginxagent_0.0.1_linux_amd64/nginx-agent ./nginx-agent
docker compose up -d --force-recreate nginx
```

或者从源码编译（`-X main.version` 会把版本号写进 `/api/v1/status`）：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w -X main.version=0.0.1" -o nginx-agent .
docker compose up -d --force-recreate nginx
```

升级期间 nginx 会短暂中断（容器重建）。如果在意，可以先 `curl .../api/v1/config/test` 确认配置没问题，再重建。

Linux 服务器上如果容器报 `permission denied`，给二进制补执行权限：`chmod +x nginx-agent`。

## 日志

| 文件 | 内容 |
|---|---|
| `logs/access.log` / `logs/error.log` | nginx 访问/错误日志，nginx-ui 可在线查看 |
| `docker logs mynginx` | agent 日志 + nginx 前台输出 |
| `docker logs nginx-ui` | 控制台日志，含自定义命令的 curl 输出 |

agent 日志每条请求一行（方法、路径、状态码、来源、耗时）。要更详细：

```bash
# compose.yaml 里把 NGINX_AGENT_LOG_LEVEL 改成 debug 后
docker compose up -d
```

日志轮转：nginx-ui 自带 logrotate 能力（`NGINX_UI_LOGROTATE_ENABLED` / `NGINX_UI_LOGROTATE_CMD` / `NGINX_UI_LOGROTATE_INTERVAL`），需要它对共享的 `logs/` 有写权限。默认 `logs/` 在 nginx-ui 容器里是只读挂载，要启用轮转就把 `:ro` 去掉。

## 备份与迁移

整目录拷贝即可，无状态在容器里：

```
config/  ui/              # 必须（证书在 config/certs/）
logs/  run/  www/         # 可选（www 是站点内容，自己按需备份）
```

`ui/` 里有 nginx-ui 的数据库（账号、站点元数据）和插件，迁移时一起带走；`config/certs/` 里的私钥注意权限。

## 排查清单

### 站点打不开

```bash
docker compose ps                       # 两个容器是否 healthy
docker logs --tail 50 mynginx           # nginx 是否启动失败（[emerg]）
docker exec mynginx ls /etc/nginx/sites-enabled
docker exec mynginx nginx -T | grep server_name
```

依次确认：容器在跑 → 配置里确有该 server → `sites-enabled` 里有软链 → DNS/端口通。

### 改完配置点重载失败

```bash
docker logs --tail 30 nginx-ui          # 看 curl 返回值/报错
docker exec nginx-ui sh -c "curl -fsS -X POST 'http://nginx:18080/api/v1/config/test?token=你的token'"
```

- `401` → `.env` 里的 token 与容器里不一致，改完要 `docker compose up -d`
- `Could not resolve host: nginx` → 服务名/网络不对
- `422` → 配置本身有错，看返回的 `output`

### 端口被占

`listen 80` 或 `443` 起不来时，`docker logs mynginx` 会有 `bind() ... address already in use`。检查宿主机是否还有别的 nginx 在跑（比如旧的宿主机安装）。上次主进程被强杀留下的 worker 不需要手工清，agent 重启前会清理整个进程组。

### 容器一直 Restarting

先看日志：

```bash
docker logs --tail 20 mynginx
```

| 日志 | 原因 | 处理 |
|---|---|---|
| `exec /usr/local/bin/nginx-agent failed: No such file or directory` | 没把二进制放到 `./nginx-agent` | 编译/上传 `nginx-agent` 后 `docker compose up -d --force-recreate nginx` |
| `exec ... failed: Permission denied` | `./nginx-agent` 不存在，被 Docker 建成同名目录；或缺少执行位 | `rm -rf nginx-agent` 后放真实文件，`chmod +x nginx-agent` |
| `NGINX_AGENT_TOKEN 必须设置` | 缺 `.env` | 写 `.env` 后 `docker compose up -d` |

`./bin` 是整目录挂载，所以换二进制后仍然要 `--force-recreate` 让容器用上新文件。

### 想看 nginx 是否被自动拉起过

```bash
docker exec nginx-ui sh -c "curl -fsS 'http://nginx:18080/api/v1/status?token=你的token'"
```

看 `restart_count` 和 `last_exit_code`：`-1` 表示被信号杀死，`1` 通常是启动失败（端口占用、配置错）。

### 时间不对

nginx 日志和 JSON 时间都受 `TZ` 影响，compose 默认 `Asia/Shanghai`，改 `.env` 里 `TZ=` 后重建容器。

## 安全建议

- `9000` 端口当前对全网卡发布，正式环境请加防火墙白名单，或用 nginx 反代到内网域名并加认证。
- token 用足够长的随机串；`?token=` 形式会进代理日志，对外链路优先用 header 形式。
- `config/` 在 nginx 容器里是只读挂载，只有 nginx-ui 能写，缩小误改和攻击面。
- `docs/nginx-ui.md` 里提到的挂 `docker.sock` 方案权限过大，默认不启用。
