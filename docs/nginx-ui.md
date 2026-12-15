# nginx-ui 集成说明

本方案里 nginx-ui 只做控制台，真正的 nginx 在另一个容器里由 `nginx-agent` 监管。本文说明这样接的原因、关键配置和建站流程。

## 为什么不用默认姿势

nginx-ui 官方镜像自带 nginx，默认「谁管谁」的模型是它自己容器里的那个 nginx；要管别的容器里的 nginx，官方给的是 `ContainerName` + 挂 `/var/run/docker.sock`（等价于给 UI 宿主机 root）。本方案改成：

1. `NGINX_UI_DISABLE_BUNDLED_NGINX=true` 关掉自带 nginx（s6 会打印 `Bundled Nginx is disabled; keeping the service idle`）；
2. 两个容器把同一份 `config/` 挂到同一个绝对路径 `/etc/nginx`，UI 直接读写文件；
3. 配置检查/重载/重启三条命令改成 `curl` 调 agent API，token 鉴权。

结果：UI 负责「改文件」，agent 负责「动进程」，UI 拿不到宿主机权限，nginx 进程始终只有 agent 一个父进程。

## 关键环境变量

```yaml
NGINX_UI_DISABLE_BUNDLED_NGINX: "true"          # 不启动镜像自带 nginx
NGINX_UI_NGINX_CONFIG_DIR: "/etc/nginx"         # 与 nginx 容器路径完全一致
NGINX_UI_NGINX_PID_PATH: "/run/nginx/nginx.pid" # 与 nginx.conf 里 pid 指令一致
NGINX_UI_NGINX_ACCESS_LOG_PATH: "/var/log/nginx/access.log"
NGINX_UI_NGINX_ERROR_LOG_PATH: "/var/log/nginx/error.log"
NGINX_UI_NGINX_LOG_DIR_WHITE_LIST: "/var/log/nginx"

NGINX_UI_NGINX_TEST_CONFIG_CMD: "curl -fsS --max-time 30 -X POST http://nginx:18080/api/v1/config/test?token=${NGINX_AGENT_TOKEN}"
NGINX_UI_NGINX_RELOAD_CMD:      "curl -fsS --max-time 30 -X POST http://nginx:18080/api/v1/reload?token=${NGINX_AGENT_TOKEN}"
NGINX_UI_NGINX_RESTART_CMD:     "curl -fsS --max-time 60 -X POST http://nginx:18080/api/v1/restart?token=${NGINX_AGENT_TOKEN}"
```

几个容易踩的点：

- **路径必须字面一致**：nginx-ui 是直接按文件路径读写的，`/etc/nginx` 在两边都要成立。
- **pid 路径**：`config/nginx.conf` 里写了 `pid /run/nginx/nginx.pid;`，UI 靠这个文件判断 nginx 是否运行。两边共享 `run/`。
- **为什么用 `?token=`**：自定义命令字符串里带引号的 header 不保证被 shell 正确解析，URL 查询参数没有空格、不用引号，最稳。
- **`curl -f` 的意义**：配置检查失败时 agent 返回 422，`-f` 让 curl 以非 0 退出，UI 就会判定失败、不继续 reload。

## 首次初始化

1. `docker compose up -d`，等两个容器 healthy。
2. 打开 `http://<内网IP>:9000`，按向导创建管理员账号（数据落在 `ui/`）。
3. 进「偏好设置 → Nginx」确认：配置目录 `/etc/nginx`、pid `/run/nginx/nginx.pid`、三条命令是上面那三条。

## 建站流程

nginx-ui 的建站文件写在 `config/sites-available/`，启用时软链到 `config/sites-enabled/`，而 `config/nginx.conf` 里有 `include /etc/nginx/sites-enabled/*;`，所以保存后点「重载」即可，无需重建容器。

### 纯静态站（含 SPA）

1. 把构建产物放到 `www/<站点名>/`（比如 filex 共享盘里解压出 `www/web1`）。
2. UI 里新建站点：域名 `web1.domain`，`root /usr/share/nginx/html/web1;`，加：

```nginx
location / {
    try_files $uri $uri/ /index.html;
}
```

3. 保存 → 配置检查通过 → 重载。

> 仓库默认不带任何站点，泛域名/兜底规则也放在 UI 里建一次：`listen 80 default_server;` + `server_name ~^(?<site>[a-zA-Z0-9-]+)\.domain$ _;`，`root /usr/share/nginx/html/$site;`。只配了具体域名的站点不受影响。

### 静态 + 反代

```nginx
server {
    listen 80;
    server_name web1.domain;

    root  /usr/share/nginx/html/web1;
    index index.html;

    location / {
        try_files $uri $uri/ /index.html;
    }

    location /api/ {
        proxy_pass http://backend:8080/;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

`backend` 用 compose 网络里的服务名；如果后端跑在宿主机，用 `host.docker.internal` 并给 nginx 服务加 `extra_hosts: ["host.docker.internal:host-gateway"]`。

### HTTPS / 证书

- UI 里用「证书」功能申请或上传，证书文件放到 `config/certs/`（容器内 `/etc/nginx/certs`），站点配置里 `ssl_certificate` 指过去。
- 证书是按文件复用的：多个站点可以引用同一对证书文件。
- 换证书后点重载即可；两个容器是目录挂载，新文件对 nginx 容器立即可见。

### 访问认证

`config/auth/` 挂到 `/etc/nginx/auth`，站点里：

```nginx
auth_basic           "restricted";
auth_basic_user_file /etc/nginx/auth/server1.htpasswd;
```

## 常见问题

| 现象 | 原因 / 处理 |
|---|---|
| UI 显示 nginx 未运行 | `run/nginx.pid` 没共享或内容不一致；确认 `config/nginx.conf` 的 pid 与 `NGINX_UI_NGINX_PID_PATH` 相同，且 nginx 真的在跑 |
| 点重载报错，但日志没动静 | 命令没被执行：`docker logs nginx-ui` 看 curl 输出；通常是容器名/网络名不对（compose 服务名是 `nginx`） |
| 配置检查显示一坨 JSON | 正常：检查命令返回的是 agent 的 JSON，`output` 字段里才是 nginx 原始报错 |
| 重载成功但站点没生效 | 文件没在 `sites-enabled`（或没建软链）；`docker exec mynginx nginx -T \| grep <域名>` 确认 |
| 保存配置后重启容器配置丢了 | 改的是容器内 `/etc/nginx` 之外的路径；UI 必须配 `NGINX_UI_NGINX_CONFIG_DIR=/etc/nginx` |

## 替代方案：ContainerName + docker.sock

官方的跨容器控制方式是给 nginx-ui 挂 docker socket：

```yaml
# 仅供参考，默认不采用
nginx-ui:
  environment:
    NGINX_UI_NGINX_CONTAINER_NAME: "mynginx"
  volumes:
    - /var/run/docker.sock:/var/run/docker.sock
```

同时删掉三条 `NGINX_UI_NGINX_*_CMD`。功能上可用，但 UI 一旦被攻破等于拿到宿主机 root，且 agent 的鉴权与自动拉起能力被绕过，所以本项目默认走 token API。
