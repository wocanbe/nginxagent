# Changelog

版本号即 Git tag，发布产物由 `.github/workflows/release.yml` 构建。

## 0.0.1 - 2026-12-15

首个公开版本。

### 新增

- `nginx-agent`：以容器入口身份前台拉起 nginx，接管 `SIGTERM`/`SIGINT`/`SIGQUIT` 优雅停机
- nginx 异常退出后按 1s → 30s 指数退避自动拉起，并清理残留进程组
- 带 token 的 HTTP API：`/healthz`、`/api/v1/status`、`/api/v1/config/test`、`/api/v1/reload`、`/api/v1/restart`
- token 支持 `Authorization: Bearer`、`X-Nginx-Agent-Token` 头与 `?token=` 查询参数三种方式
- `nginx:alpine` + `nginx-ui` 的 compose 编排：nginx-ui 关闭自带 nginx，通过 token API 操作真实 nginx，不挂 `docker.sock`
- 文档：README、API 参考、nginx-ui 集成说明、运维手册
