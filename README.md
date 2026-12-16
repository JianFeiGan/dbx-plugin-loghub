# OpsHub 日志查询 · DBX 插件

在 DBX 内连接 OpsHub 日志系统（LogHub），浏览数据源与服务、按关键字与时间范围检索日志，并通过只读 MCP 工具供外部 AI 调用。

- 插件 ID：`io.github.jianfeigan.loghub`
- 连接类型：`loghub-mcp`
- 版本：`0.1.9`
- 形态：Go sidecar + 单文件静态工作台
- 许可证：Apache-2.0

## 功能

| 能力 | 说明 |
| --- | --- |
| 连接 | Access Token（必填）+ Refresh Token（可选）；401 时自动刷新一次 |
| 工作台 | 「日志查询」「链路追踪」两个页签：服务名支持输入搜索；日志侧含数据源、服务（必填）、关键字、相对/自定义时间、条数、排序、结果与原始 JSON；链路侧含 traces 数据源、服务、操作、最小耗时、相对/自定义时间、条数，点击查看 span 与关联日志；详情支持一键复制 |
| 安全 | 全部为读接口，不提供任何写操作；Token 只在 sidecar 内存中使用，不落盘、不写日志 |

## MCP 工具

| 工具 | 作用 | OpsHub API | 访问 |
| --- | --- | --- | --- |
| `list_datasources` | 列出已配置数据源，`code` 供后续查询使用 | `GET /api/v1/loghub/logs/datasources` | 只读 |
| `list_services` | 按数据源/关键字/时间列出服务 | `GET /api/v1/loghub/logs/services` | 只读 |
| `search_logs` | 按服务/关键字/时间检索日志，返回 `items`、`total`、`has_more`、`next_cursor` | `POST /api/v1/loghub/logs/search` | 只读 |
| `get_log_context` | 取单条日志前后上下文 | `POST /api/v1/loghub/logs/context` | 只读 |
| `list_trace_services` | 列出 traces 数据源下的服务 | `GET /api/v1/loghub/traces/services` | 只读 |
| `search_traces` | 搜索链路追踪，返回 `traces`、`total`、`limit`、`error` | `GET /api/v1/loghub/traces` | 只读 |
| `get_trace` | 查看单条 trace 详情与 spans | `GET /api/v1/loghub/traces/{traceId}` | 只读 |
| `get_trace_logs` | 查询 trace 关联日志 | `POST /api/v1/loghub/traces/{traceId}/logs` | 只读 |

工作台日志页额外使用 `GET /api/v1/loghub/logs/datasources/active?category=logs` 与 `GET /api/v1/loghub/logs/fields`（字段接口暂未在 UI 中展示）；链路页使用 `GET /api/v1/loghub/traces`、`/traces/services`、`/traces/{traceId}` 与 `POST /traces/{traceId}/logs`。

> 接口前缀说明：线上前端实际使用 `/api/v1/loghub/logs/*`；认证相关为 `/api/v1/auth/refresh` 与 `/api/v1/auth/me`。插件会把 `base_url` 自动归一化为 `/api/v1/loghub`，因此连接里填站点根地址即可。

`search_logs` 参数：

| 参数 | 说明 |
| --- | --- |
| `service` | **必填**。服务名，来自 `list_services`；OpsHub 服务端要求按服务查询（防止全量扫描） |
| `queryText` | 可选。日志关键字过滤 |
| `relative` | `15m`、`1h`、`1d` 等 `<数字><s|m|h|d>`，与显式时间互斥 |
| `startTime` / `endTime` | epoch 毫秒、10 位秒或 RFC3339；必须同时提供且结束晚于开始；未给时间默认最近 1 小时 |
| `datasource` | 数据源 `code`；不传由服务端使用当前激活数据源 |
| `limit` | 仅支持 `100` / `500` / `1000` / `2000`，默认 `100` |
| `sortDirection` | `asc` / `desc`，默认 `desc` |

不暴露 `environment` 参数：真实 OpsHub 后端对 `environment` 有缺陷，任何值都会被拼成 Loki 语法并报 `unexpected .`。只传 `queryText` 会被服务端拒绝，因此插件强制要求 `service`。

请求体与线上前端一致（未使用的 `preset` 键会省略）：

```json
{
  "time_range": { "relative": "15m", "start": null, "end": null },
  "service": "demo-service",
  "query_text": "timeout",
  "filters": [],
  "limit": 100,
  "sort": { "field": "timestamp", "direction": "desc" },
  "datasource": "prod-logs"
}
```

响应保留 `items`、`total`、`has_more` 与 `next_cursor`：

```json
{
  "items": [{ "timestamp": 1700000000000, "labels": {}, "message": "..." }],
  "total": 42,
  "has_more": true,
  "next_cursor": null
}
```

### Traces 工具参数

数据源示例：日志用 `prod-logs`，链路用 `prod-traces`。

| 工具 | 参数 |
| --- | --- |
| `list_trace_services` | `datasource` 必填；`relative` 或 `startTime`/`endTime` 可选，互斥；都不传时不限制时间 |
| `search_traces` | `datasource` 必填；`service`、`operation`、`minDuration`（如 `100ms`、`1s`）可选；`relative` 与 `startTime`/`endTime` 互斥，未给时间默认最近 1 小时；`limit` 仅 `20`/`50`/`100`，默认 `20` |
| `get_trace` | `traceId` 与 `datasource` 必填；`traceId` 需为 16-64 位十六进制 |
| `get_trace_logs` | `traceId` 与 `traceDatasource` 必填；`logsDatasource` 可选；`limit` 默认 `100`，范围 `1-1000` |

Traces 响应中的 `error` 字段原样透传：Tempo 数据源未配置关联日志源时，`get_trace_logs` 会返回 `"Tempo 数据源未配置关联日志数据源"`，不会转成工具错误。

## 连接配置

| 字段 | 说明 |
| --- | --- |
| OpsHub 地址 | 填写你的 OpsHub 地址，也接受带 `/api/v1` 或 `/api/v1/loghub` 的地址 |
| Access Token | 必填；以 `Authorization: Bearer <token>` 发送 |
| Refresh Token | 可选；Access Token 失效时调用 `/auth/refresh` 换新 token。OpsHub 会轮换 refresh_token，刷新结果落盘后重启仍有效 |
| 请求超时 | 默认 30 秒 |
| 跳过 TLS 证书校验 | 仅内网自签证书场景开启 |

凭证优先级：已持久化的刷新结果 → 连接配置的 Access Token → Refresh Token。两者都失效时返回明确提示，要求重新粘贴 token。刷新后的 token 会写入插件数据目录 `token.json`（权限 0600），不会写日志。

### OpsHub 登录与 Token 获取

OpsHub 没有账号密码体系，唯一启用的认证源是 OIDC（企业 SSO）。Sidecar 无法完成 SSO 扫码，因此插件不实现浏览器登录或 OAuth：

1. 在浏览器打开 `https://opshub.example.com`，完成 SSO 扫码登录。
2. 打开浏览器开发者工具 → Application / Storage → Local Storage → `https://opshub.example.com`。
3. 复制 `opshub_access_token` 填入连接的 Access Token；如需自动刷新，再复制 `opshub_refresh_token` 填入 Refresh Token。
4. 保存连接后，插件用 `GET /api/v1/auth/me` 验证 token 并展示当前用户。该接口未认证时返回 403 `Not authenticated`，插件会把它与业务接口的 401 一样视为 token 失效，并在已配置 Refresh Token 时自动刷新后重试。
5. 刷新成功后新 token 会写入插件数据目录的 `token.json`，sidecar 重启后自动复用。重新粘贴 token 时，配置与落盘记录不一致，旧记录自动作废。

## 构建与验证

```powershell
cd backend
go vet ./...
go test ./...
go build -o bin/dbx-plugin-loghub .
cd ..
python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-loghub
node scripts/check-version.mjs

# 打包（需要 Go 在 PATH）
npx --yes @dbx-app/plugin-cli@0.1.9 package .
```

`scripts/probe-mcp.py` 当前覆盖 55 项检查：8 个只读工具、logs/traces 请求体与 query 参数、token 透传与 401/403 刷新、traceId/limit/时间/缺参校验，以及 Tempo error 字段透传。

安装：DBX 插件中心 → 设置 → 允许未签名开发包 → 从文件安装 `dist/io.github.jianfeigan.loghub-0.1.9-<platform>.dbxp`。

### 打包产物

发布由 GitHub Release 触发（`.github/workflows/plugin-release.yml` 调用官方 reusable workflow），自动为 5 个平台构建未签名 `.dbxp` 与 `artifact.json`，见 [Releases](https://github.com/JianFeiGan/dbx-plugin-loghub/releases)。

## 真实联调

probe 使用本地 fake OpsHub，不依赖真实凭证。

已使用 OpsHub 生产环境（`https://opshub.example.com`，OIDC 登录）实测通过（2026-11-27）：

- `connection/test`：`GET /auth/me` 返回 `auth_source=oidc`
- `list_datasources`：返回 `prod-logs`（默认）、`test-logs` 等数据源示例
- `list_services`：按时间范围返回服务列表
- `search_logs`：`service=demo-service` + `queryText=timeout` + `relative=15m` 返回 100 条，`total=100`、`has_more=true`
- `get_log_context`：用返回日志的 timestamp/labels/stream 取得 before=2、after=2
- 只传 queryText 时在 sidecar 本地被拒绝（service 必填）

Traces 真实联调（0.1.2 起，示例数据源 `prod-traces`）：

- `list_trace_services`：`relative=1h` 返回 14 个服务
- `search_traces`：`relative=1h&limit=20` 返回 20 条，`total=20`
- `get_trace`：返回完整 spans 与服务列表
- `get_trace_logs`：返回 `logs` 数组；该 trace 无关联日志时 `logs=[]`、`error=null`
- 缺 `datasource`、非法 `traceId` 均在 sidecar 本地被拒绝
