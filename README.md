# nginxagent

[![release](https://github.com/wocanbe/nginxagent/actions/workflows/release.yml/badge.svg)](https://github.com/wocanbe/nginxagent/actions/workflows/release.yml)
[![license](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![go](https://img.shields.io/badge/go-1.22%2B-00ADD8.svg)](go.mod)

用 `nginx:alpine` + 自研 `nginx-agent` 跑 nginx，用 `nginx-ui` 做可视化控制台的单机部署方案。

核心思路：nginx 容器不再由镜像默认入口启动，而是由 [nginx-agent](main.go) 作为入口进程：

- 它以前台方式拉起 `nginx`，自己当父进程做监管（异常退出按退避策略自动拉起）；
- 它对外提供带 token 的 HTTP API（状态、配置检查、reload、restart）；
- `nginx-ui` 关闭镜像自带的 nginx，只当控制台，通过 API 让 agent 去操作真正的 nginx，全程不挂 `docker.sock`。

## 架构

```
                 浏览器
                   │  :9000
         ┌─────────▼──────────┐        ┌────────────────────────────┐
         │      nginx-ui      │  HTTP  │   nginx 容器 (mynginx)      │
         │  uozi/nginx-ui     │───────▶│   PID1: nginx-agent         │
         │  只做 UI，无 nginx  │ token  │     └─ nginx (daemon off)   │
         └─────────┬──────────┘        └────────────▲───────────────┘
                   │  共享 config(含证书)/logs/run  │  :80 :443
                   └──────────────┬──────────────────┘
                                  │
   ┌──────────┬──────────────────┬────────────────────┐
   │ config/  │ logs/ run/ www/  │   nginx-agent     │
   └──────────┴──────────────────┴────────────────────┘
```

工作分工：

| 角色 | 负责 |
|---|---|
| `nginx-agent` | 拉起/监管 nginx 进程、执行 `nginx -t`、`reload`、优雅重启、崩了自动拉起、提供 token API |
| `nginx-ui` | 编辑配置、建站、看日志、发证书；检查/重载/重启三个动作转成 `curl` 调 agent |
| nginx 容器 | 真正对外服务 80/443，配置目录只读挂载 |

## 目录结构

```
.
├── compose.yaml              # 编排：nginx + nginx-ui
├── go.mod / *.go             # nginx-agent 源码
├── nginx-agent               # 编译产物（gitignore，compose 直接挂载它）
├── .github/workflows/        # release.yml：打 tag 自动出多架构二进制
├── LICENSE                   # MIT
├── CHANGELOG.md              # 版本变更记录
├── config/                   # 挂到两个容器的 /etc/nginx
│   ├── nginx.conf            # 主配置：include sites-enabled 和 conf.d
│   ├── mime.types            # 从 nginx 镜像拷贝的基础文件
│   ├── conf.d/               # 手写站点
│   ├── sites-available/      # nginx-ui 建站落盘目录
│   ├── sites-enabled/        # nginx-ui 建站后软链到这里
│   ├── auth/                 # htpasswd 等认证文件
│   └── certs/                # 站点证书（容器内 /etc/nginx/certs，多站复用）
├── logs/                     # access.log / error.log
├── run/                      # nginx.pid（两个容器共享）
├── www/                      # 静态发布根，对应 filex 的 www 目录
├── ui/                       # nginx-ui 的 app.ini、数据库、插件
└── docs/                     # 文档
    ├── api.md                # agent API 参考
    ├── nginx-ui.md           # nginx-ui 集成与建站
    └── operations.md         # 日常运维与排查
```

`config/`、`logs/`、`run/`、`ui/`、`www/` 都是运行时目录，首次 `docker compose up` 时自动创建（`logs/`、`run/`、`ui/`、`www/` 已在 `.gitignore` 中，`config/certs/` 只保留目录占位）。

## 快速开始

### 1. 获取 nginx-agent

三种方式任选其一。

**方式一：下载 Release（推荐）**

到 [Releases](https://github.com/wocanbe/nginxagent/releases) 下载对应架构的压缩包（`linux_amd64` / `linux_arm64`），里面已经带好 `nginx-agent`、`compose.yaml`、`config/` 模板和文档：

```bash
tar -xzf nginxagent_0.0.1_linux_amd64.tar.gz
cp -a nginxagent_0.0.1_linux_amd64/. .
```

复制后目录结构就和 [compose.yaml](compose.yaml) 期望的一致：`./nginx-agent`、`./compose.yaml`、`./config/`，不需要再手工挪二进制。

**方式二：go install**

```bash
GOOS=linux GOARCH=amd64 go install github.com/wocanbe/nginxagent@latest
# 交叉编译时 go install 会把产物放到 $GOPATH/bin/<GOOS>_<GOARCH>/ 下
mv "$(go env GOPATH)/bin/linux_amd64/nginxagent" ./nginx-agent
```

**方式三：本地编译**

容器是 Alpine（musl），必须静态编译，不能直接把 Windows/macOS 的产物扔进去：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w" -o nginx-agent .
```

版本号通过 `-X main.version=...` 注入（例如 `-ldflags "-s -w -X main.version=0.0.1"`），不注入时显示 `dev`，可在 `/api/v1/status` 的 `agent.version` 和 `/healthz` 里看到。

> 容器**不会**自动构建 agent：`./nginx-agent` 是以只读单文件挂进容器的。务必确认它存在且是 linux 可执行文件（`file nginx-agent` 显示 `ELF 64-bit`）；如果这个路径不存在，Docker 会自动建成同名目录，容器日志会报 `Permission denied`。

### 2. 准备 token

```bash
echo "NGINX_AGENT_TOKEN=$(openssl rand -hex 32)" > .env
```

没有 `.env` 或变量为空时，`docker compose up` 会直接报错退出（`${NGINX_AGENT_TOKEN:?...}`），不会起一个没有鉴权的服务。

### 3. 启动

```bash
docker compose up -d
docker compose ps
```

两个容器都 healthy 后：

- 站点：`http://<服务器 IP>:80`。仓库不带任何站点，先在 nginx-ui 里建（见下）
- 控制台：`http://<服务器 IP>:9000`，首次访问按向导创建管理员账号

### 4. 泛域名站点

仓库不内置兜底站点，泛域名规则在 nginx-ui 里建一次即可（新建站点，域名填正则、根目录带变量）：

```nginx
server {
    listen 80 default_server;
    server_name ~^(?<site>[a-zA-Z0-9-]+)\.domain$ _;



    root  /usr/share/nginx/html/$site;
    index index.html;

    location / {
        try_files $uri $uri/ /index.html;
    }
}
```

这样 `web1.domain` 自动读 `www/web1`，`try_files` 兜到 `index.html`（SPA 可用）：上传 `web1.zip`、解压成 `www/web1` 就能访问。需要 `/api` 反代时，再为具体域名单独建站点，静态部分指向同一目录。

没有匹配到任何 `server_name` 的请求会落到这条 `default_server` 上；如果你不建它，这类请求直接 404。

## 环境变量

### nginx 容器 / agent

| 变量 | 默认值 | 说明 |
|---|---|---|
| `NGINX_AGENT_TOKEN` | 无（必填） | API 鉴权 token |
| `NGINX_AGENT_ADDR` | `0.0.0.0:8080` | agent 监听地址，compose 里设为 `0.0.0.0:18080` |
| `NGINX_BIN` | `nginx` | nginx 可执行文件 |
| `NGINX_CONF` | `/etc/nginx/nginx.conf` | 主配置路径 |
| `NGINX_PREFIX` | `/etc/nginx` | nginx 前缀目录 |
| `NGINX_AGENT_STOP_TIMEOUT` | `15s` | 停止 nginx 时等待优雅退出的上限，超时强杀 |
| `NGINX_AGENT_AUTO_RESTART` | `true` | nginx 异常退出后自动拉起（1s→30s 指数退避） |
| `NGINX_AGENT_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `TZ` | `Asia/Shanghai` | 时区 |

### nginx-ui 容器

关键变量见 [compose.yaml](compose.yaml)，重点三项是把动作转给 agent：

```yaml
NGINX_UI_NGINX_TEST_CONFIG_CMD: "curl ... /api/v1/config/test?token=..."
NGINX_UI_NGINX_RELOAD_CMD:      "curl ... /api/v1/reload?token=..."
NGINX_UI_NGINX_RESTART_CMD:     "curl ... /api/v1/restart?token=..."
```

## API 一览

仅 `/healthz` 免鉴权；其余需要 `Authorization: Bearer <token>`、`X-Nginx-Agent-Token: <token>` 或 `?token=<token>`。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/healthz` | 存活探针，返回 agent 版本 |
| GET | `/api/v1/status` | nginx 运行状态、pid、版本、uptime、重启次数、上次退出码、上次检查结果 |
| GET/POST | `/api/v1/config/test` | 执行 `nginx -t`，通过 200、失败 422 |
| POST | `/api/v1/reload` | `nginx -s reload` 平滑加载配置 |
| POST | `/api/v1/restart` | 优雅停止后重新启动 nginx |

完整字段、状态码和示例见 [docs/api.md](docs/api.md)。

## 相关文档

- [docs/api.md](docs/api.md)：API 参考与 curl 示例
- [docs/nginx-ui.md](docs/nginx-ui.md)：nginx-ui 集成原理、首次初始化、建站流程、替代方案对比
- [docs/operations.md](docs/operations.md)：发布站点、反代、证书、日志、升级 agent、故障排查

## 设计要点

- **进程组隔离**：nginx 以 `Setpgid` 独立进程组启动，重启/清理时对 `-pgid` 发信号，避免主进程被强杀后 worker 变孤儿继续占用 80 端口。
- **优雅停机**：nginx 官方镜像声明 `STOPSIGNAL SIGQUIT`，agent 同时接管 `SIGTERM`/`SIGINT`/`SIGQUIT`，`docker stop` 走优雅退出而不是 Go runtime 崩溃。
- **pid 共享**：`config/nginx.conf` 把 pid 写到 `/run/nginx/nginx.pid`，与 nginx-ui 共享 `run/`，UI 靠它判断 nginx 是否在跑。
- **不挂 docker.sock**：nginx-ui 没有宿主机 root 权限，所有 nginx 操作只能通过带 token 的 API 间接完成。
- **配置目录整目录挂载**：nginx 侧只读、UI 侧可写，UI 建站/改配置后直接 `reload` 即可生效，不用重建容器。

## 发布（维护者）

发布产物由 [.github/workflows/release.yml](.github/workflows/release.yml) 自动构建：推一个形如 `0.0.1` 的 tag 即可（**不带 `v` 前缀**）。

```bash
git tag 0.0.1
git push origin 0.0.1
```

工作流会在 `golang:1.22-alpine` 容器里静态编译 `linux/amd64` 和 `linux/arm64`，产出：

| 产物 | 内容 |
|---|---|
| `nginxagent_<tag>_linux_<arch>.tar.gz` | `nginx-agent`、`compose.yaml`、`config/` 模板、`docs/`、`README.md`、`LICENSE`、`CHANGELOG.md` |
| `*.tar.gz.sha256` / `checksums.txt` | 校验和 |

同时按 tag 生成 GitHub Release 说明。发版前记得更新 [CHANGELOG.md](CHANGELOG.md)。

## 许可证

[MIT](LICENSE) © 2026 wocanbe
