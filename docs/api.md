# nginx-agent API

nginx-agent 监听在 nginx 容器内的 `18080` 端口（`NGINX_AGENT_ADDR`），默认只在 compose 内网可达，不对宿主机发布。

## 鉴权

除 `/healthz` 外，所有接口都要带 token，支持三种写法（任选其一）：

```bash
# 1. Bearer
-H "Authorization: Bearer $TOKEN"
# 2. 自定义头
-H "X-Nginx-Agent-Token: $TOKEN"
# 3. 查询参数（给 nginx-ui 自定义命令这类不方便加引号的场景）
POST "http://nginx:18080/api/v1/reload?token=$TOKEN"
```

比较使用常量时间比较；缺失或错误返回 `401`，并带 `WWW-Authenticate: Bearer realm="nginx-agent"`。

> 查询参数形式的 token 可能出现在代理访问日志里。仅限内网使用；对外暴露时请用前两种方式。

## 通用约定

- 请求/响应均为 JSON（`Content-Type: application/json; charset=utf-8`）。
- 时间字段为 RFC3339（容器 `TZ` 决定时区）。
- 所有会改动 nginx 的操作在 agent 内部串行执行，避免并发 reload/restart 打架。

## GET /healthz

免鉴权存活探针，供 `healthcheck` 使用，不碰 nginx。

```json
{ "status": "ok", "version": "1.0.0" }
```

## GET /api/v1/status

返回 agent 和 nginx 的状态快照。

```json
{
  "agent": {
    "version": "1.0.0",
    "uptime_seconds": 120
  },
  "nginx": {
    "running": true,
    "pid": 13,
    "version": "nginx version: nginx/1.31.11",
    "started_at": "2026-12-15T02:56:09.659987916Z",
    "uptime_seconds": 118,
    "restart_count": 0,
    "last_exit_code": null,
    "exited_at": null,
    "last_reload_at": "2026-12-15T03:01:12.482111+08:00",
    "last_config_test": {
      "ok": true,
      "output": "nginx: the configuration file /etc/nginx/nginx.conf syntax is ok\nnginx: configuration file /etc/nginx/nginx.conf test is successful",
      "at": "2026-12-15T03:01:10.113295+08:00"
    },
    "auto_restart": true
  }
}
```

| 字段 | 说明 |
|---|---|
| `nginx.running` | nginx 主进程是否存在（agent 视角，比看 pid 文件更准） |
| `nginx.pid` | 主进程 pid，未运行为 `0` |
| `nginx.version` | `nginx -v` 的输出 |
| `nginx.started_at` / `uptime_seconds` | 当前主进程启动时间与已运行秒数 |
| `nginx.restart_count` | agent 启动以来因异常退出自动拉起的次数；手动 restart 成功会归零 |
| `nginx.last_exit_code` / `exited_at` | 上次退出码与时间；被信号杀死为 `-1`。从未退出过则为 `null` |
| `nginx.last_reload_at` | 上次 reload 成功时间 |
| `nginx.last_config_test` | 最近一次 `nginx -t` 的结果（进程内缓存，重启 agent 后清空） |
| `nginx.auto_restart` | 是否开启异常自动拉起 |

## GET|POST /api/v1/config/test

执行 `nginx -p <prefix> -c <conf> -t`。

- 通过：`200`
- 未通过：`422`（JSON 里带 nginx 的原始报错）

```json
{
  "ok": false,
  "output": "nginx: [emerg] unknown directive \"broken_directive_xyz\" in /etc/nginx/sites-available/web1.conf:17\nnginx: configuration file /etc/nginx/nginx.conf test failed",
  "checked_at": "2026-12-15T02:56:35.099053988Z"
}
```

结果会同时写入 status 的 `last_config_test`，方便监控端直接读状态而不必重复触发检查。

推荐调用顺序（也是 nginx-ui 的流程）：**先 test，`ok=true` 再 reload**，`ok=false` 时不要把错误配置加载进去。

## POST /api/v1/reload

执行 `nginx -s reload`，平滑加载新配置（不断连接、不换主进程 pid）。

```json
{ "ok": true, "action": "reload" }
```

| 状态码 | 场景 |
|---|---|
| `200` | reload 成功 |
| `409` | nginx 未在运行（`error: "nginx 未在运行"`） |
| `500` | nginx 拒绝 reload（配置有错等），`output` 带原始输出 |

`nginx -s reload` 无正常输出，所以成功的 `output` 通常为空。

## POST /api/v1/restart

先向 nginx 进程组发 `SIGQUIT` 优雅退出（`NGINX_AGENT_STOP_TIMEOUT` 内等不到就 `SIGKILL` 整组），再重新拉起。

```json
{
  "ok": true,
  "action": "restart",
  "output": "停止 nginx (pid 13)\nnginx 已停止\nnginx 已启动 (pid 90)"
}
```

| 状态码 | 场景 |
|---|---|
| `200` | 重启成功 |
| `500` | 停止超时或新进程启动失败（例如 80 端口被占），`output` 保留已完成的步骤 |

> 能 reload 就不要 restart。restart 会断开连接，且 pid 变化。

## 在宿主机上手工调试

agent 端口默认不发布到宿主机。临时调试可以进容器执行：

```powershell
docker exec nginx-ui sh -c "curl -fsS 'http://nginx:18080/api/v1/status?token=你的token'"
```

或在 compose 里给 nginx 服务临时加 `127.0.0.1:18080:18080` 端口映射，然后：

```powershell
$h = @{ Authorization = "Bearer 你的token" }
Invoke-RestMethod -Uri http://127.0.0.1:18080/api/v1/status -Headers $h | ConvertTo-Json -Depth 5
```

## 信号与生命周期

| 信号 | 行为 |
|---|---|
| `SIGTERM` / `SIGINT` / `SIGQUIT` | agent 优雅退出：先停 HTTP 服务，再 `SIGQUIT` nginx 整组并等待退出 |
| 子进程意外退出 | 若 `NGINX_AGENT_AUTO_RESTART=true`，先清理残留进程组，再按 1s、2s、4s…（上限 30s）退避拉起 |

`SIGQUIT` 也接管的原因：nginx 官方镜像的 `STOPSIGNAL` 是 `SIGQUIT`，`docker stop` 会把 `SIGQUIT` 直接发给入口进程，不接管会被 Go runtime 当作崩溃处理（打印堆栈并留下 worker）。
