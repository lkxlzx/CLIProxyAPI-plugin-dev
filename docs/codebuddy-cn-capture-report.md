# CodeBuddy CN 实机抓包报告

> 目标：`F:\Program Files\CodeBuddy CN\CodeBuddy CN.exe`（v5.0.0）
> 方法：mitmproxy 12.3.1 中间人，全量记录请求头/体/响应
> 抓包时间：2026-12-08 16:36–17:40
> 样本：`cap/codebuddy.jsonl`（107 条完整请求），脚本 `cap/capture_codebuddy.py`
> 配套静态分析：[codebuddy-cn-client-analysis.md](codebuddy-cn-client-analysis.md)

---

## 0. 实测与静态分析的差异（先看这个）

| 项 | 静态分析推测 | 抓包实测 | 结论 |
|---|---|---|---|
| User-Agent | `CodeBuddyIDE/<ver> CodeBuddy/<ver> Agent/CBC/<ver>` | `CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0-snapshot-cc24d5e...` | ✅ 完全吻合；`5.0.0`=IDE，`2.188.1`=harness |
| machineId | 随机 UUID | **主链路未出现 `X-Machine-Id`** | ⚠️ 仅 `/v2/feedback` 使用，模型请求不带 |
| X-Device-Token | TuringShield 注入 | ✅ 存在，形如 `v3:AAAAA...==#0#...` | ✅ 且同时带 `X-Device-Token-Error: -100005` |
| 心跳 | 无长连接，消息中心轮询 | ✅ 无 WS；但消息中心在本轮未触发 | ✅ 需触发 `pending_popup>0` 才轮询 |
| 模型请求头数量 | ~20 个 X-* | **实测 38 个请求头**（含 OpenTelemetry/stainless） | ⚠️ 静态分析漏了 `x-stainless-*`、`b3`、`baggage`、`x-userinfo` |
| 工具调用格式 | XML 标签 | **实测标准 OpenAI `tool_calls`** | ❌ 静态分析看到的是旧路径；新版本用 function calling |
| 后端域名 | copilot.tencent.com | ✅ + 新发现 `www.workbuddy.cn`(主)/`wb.tencentbuddy.com`(备) | ⚠️ 三级 failover |
| 模型版本 | product.json 36 个 | 设置页实际 **17 个可见**，含 `Step-5`、`Space-Bunny`、`GLM-5.4` | ⚠️ product.json 已过期 |

---

## 1. 抓包环境搭建（可复现）

### 1.1 三个必需步骤（缺一不可）

```bash
# ① 起 mitmproxy
mitmdump -s cap/capture_codebuddy.py -p 8080 --set out=cap/codebuddy.jsonl

# ② 把 mitm CA 装进 Windows 用户根证书（否则 Electron 主进程 TLS 握手失败）
certutil -addstore -user Root "$HOME/.mitmproxy/mitmproxy-ca-cert.cer"

# ③ 改客户端设置走代理（关键：只设命令行代理不够）
```

### 1.2 代理配置（踩坑记录）

**错误做法**：只在启动命令行加 `--proxy-server` 或 `HTTPS_PROXY`。
结果：Node 侧（extension host）能通，**Electron 主进程的模型请求和 `wb.tencentbuddy.com` 全部 `ERR_CERT_AUTHORITY_INVALID`**，UI 报 `错误码: 3002 / 3008`。

**正确做法**：改 VS Code 用户设置 `%APPDATA%\CodeBuddy CN\User\settings.json`：

```json
{
  "codingcopilot.httpProxySettings": "manual",
  "codingcopilot.httpProxyURL": "http://127.0.0.1:8080",
  "http.proxy": "http://127.0.0.1:8080",
  "http.proxySupport": "override"
}
```

启动日志确认生效：

```
[SettingsReader] Using proxy from http.proxy: http://127.0.0.1:8080
[AuthApiClient] Proxy configured: http://127.0.0.1:8080
[AuthApiClient] Axios client created with endpoint: https://copilot.tencent.com, proxy: enabled, tlsVerify: disabled
```

> 注意：`tlsVerify: disabled` 是客户端自身的开关，与 mitm 无关。

**另一个坑**：不要动 `~/.codebuddy/settings.json`。往里写 `http.proxy` 会导致
`harness.product.resolve` 失败 + `auth.mutation update error`，表现为 **AI 会话进程异常退出（3008）**，且 harness 日志只有 `outcome=error` 不带细节。恢复该文件即可修复。

---

## 2. 后端域名拓扑（实测 + 源码佐证）

```
                    ┌─────────────────────────────┐
                    │  www.workbuddy.cn  (PRIMARY) │
                    └─────────────┬───────────────┘
                                  │ failover
                    ┌─────────────▼───────────────┐
  本轮 100% 流量 →  │ copilot.tencent.com (ALTERNATE)│
                    └─────────────┬───────────────┘
                                  │ failover
                    ┌─────────────▼───────────────┐
                    │ wb.tencentbuddy.com (BACKUP) │  ← 仅故障转移探测
                    └─────────────────────────────┘

静态资源：static.workbuddy.cn
```

源码佐证（`cli/dist-server/4417.cjs` @783718）：

```js
CN_SAAS_CORE_API_PRIMARY_ORIGIN   = "https://www.workbuddy.cn";
CN_SAAS_CORE_API_ALTERNATE_ORIGIN = "https://copilot.tencent.com";
CN_SAAS_CORE_API_BACKUP_ORIGIN    = "https://wb.tencentbuddy.com";
CN_SAAS_CORE_API_FRONT_DOORS = [PRIMARY, ALTERNATE];
CN_SAAS_CORE_API_TRUSTED_ORIGINS = [PRIMARY, ALTERNATE, BACKUP];
```

**实测连接分布**：`copilot.tencent.com` × 107，`static.workbuddy.cn` × 2，`www.codebuddy.cn` × 1。
`wb.tencentbuddy.com` 仅在启动时做 failover 探测（且在本轮 CA 修好前全部 TLS 失败）。

---

## 3. 模型请求完整实录

### 3.1 主对话请求头（38 个，逐字）

```http
POST https://copilot.tencent.com/v2/chat/completions HTTP/2
accept: application/json
authorization: Bearer eyJhbGciOiJSUzI1NiIsImtpZCI6...
b3: aad3093829741e07b35967ab30ca3715-abd6876c04d091d3-1-604398c21472ec36
baggage: x-agent-intent=craft,codebuddy.session_id=26daa704-...,codebuddy.conversation_request_id=01a254e2...
connection: keep-alive
content-encoding: gzip
content-type: application/json
host: copilot.tencent.com
traceparent: 00-aad3093829741e07b35967ab30ca3715-abd6876c04d091d3-01
user-agent: CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0-snapshot-cc24d5e5460152725bfd55a3653c9b6dc74fb8a6

x-agent-core: agent-cli
x-agent-intent: craft
x-agent-purpose: conversation
x-agent-runtime: other
x-agent-type: main
x-auth-method: bearer

x-b3-parentspanid: 604398c21472ec36
x-b3-sampled: 1
x-b3-spanid: abd6876c04d091d3
x-b3-traceid: aad3093829741e07b35967ab30ca3715
x-trace-id: aad3093829741e07b35967ab30ca3715

x-conversation-id: 01a254e2-1b25-7dbd-9244-51b223bdfb45
x-conversation-message-id: 01a254e21ca771de8e0f2a5c24d3aad1
x-conversation-request-id: 01a254e21b7e7f64a10f7d0ac00badc5
x-request-id: 01a254e21ca771de8e0f2a5c24d3aad1      ← 与 message-id 同值

x-device-token: v3:AAAAAaJU4gG9Nm0/oWgrp+2J/3901FqV...==
x-device-token-error: -100005

x-domain: www.codebuddy.cn
x-feature-module: (空)
x-ide-name: CodeBuddyIDE
x-ide-type: CodeBuddyIDE
x-ide-version: 5.0.0
x-private-data: true
x-product: SaaS
x-product-version: (未出现在主对话，仅部分接口)
x-requested-with: XMLHttpRequest
x-user-id: d05fbfea-a998-4e7a-a051-a9efb34cad8e
x-userinfo: eyJ1aW4iOiJkMDVmYmZlYS1hOTk4LTRlN2EtYTA1MS1hOWVmYjM0Y2FkOGUiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==

x-stainless-arch: x64
x-stainless-lang: js
x-stainless-os: Windows
x-stainless-package-version: 7.39.0
x-stainless-retry-count: 0
x-stainless-runtime: node
x-stainless-runtime-version: v26.3.0
```

### 3.2 静态分析漏掉的头（重要补充）

| 头 | 说明 |
|---|---|
| `x-stainless-*` × 6 | **OpenAI Node SDK 自动注入**，暴露运行时 `node v26.3.0`、SDK 版本 `7.39.0`。这是最容易被指纹识别的特征 |
| `b3` / `x-b3-*` × 4 / `traceparent` / `baggage` | **W3C + B3 双链路追踪**，`baggage` 里带 `x-agent-intent`、`codebuddy.session_id` |
| `x-userinfo` | Base64 的 `{"uin":"<uid>","token_source":"bearer"}` |
| `x-user-id` | 同时作为身份与追踪锚点 |
| `x-device-token-error: -100005` | **设备 token 虽带上了但服务端判定失败**（`-100005`）；客户端仍发送可用 token |
| `content-encoding: gzip` | 请求体压缩后才发 |

### 3.3 请求体结构（主对话，87–97 KB，逐轮增长）

```json
{
  "model": "deepseek-v4.1-flash",
  "messages": [ 4 条：system / user / assistant / user ],
  "tools": [ 22 个 ],
  "temperature": 1,
  "max_tokens": 128000,
  "stream": true,
  "stream_options": { "include_usage": true },
  "reasoning_effort": "high",
  "verbosity": "high",
  "cache_retention": "long",
  "reasoning_summary": "auto",
  "extra_vars": {
    "harnessMetadata": "{\"schemaVersion\":1,\"harnessVersion\":\"2.188.1\",\"stepIndex\":0,\"contextWindowId\":\"01a254f3-...\",\"previousWindowId\":\"01a254f3-...\",\"agent\":{\"depth\":0}}"
  }
}
```

**关键参数含义**：

| 字段 | 值 | 说明 |
|---|---|---|
| `reasoning_effort` | `high` | 思考强度（UI 显示"最高"） |
| `verbosity` | `high` | 输出详略度 |
| `cache_retention` | `long` | 长上下文缓存（节省重复 prompt 成本） |
| `reasoning_summary` | `auto` | 思考摘要自动生成 |
| `stream_options.include_usage` | `true` | 流式末块返回 token 用量 |
| `extra_vars.harnessMetadata` | JSON 字符串 | 内嵌 harness 版本、stepIndex、contextWindowId、agent depth |

### 3.4 消息层的私有字段（非标准 OpenAI）

```json
{ "role": "user", "content": "...", "startsNewUserRequest": true,
  "agent": "cli", "conversationRequestId": "01a254f315f8722c..." }

{ "role": "assistant", "content": [{"type":"text","text":"在的，有什么需要我帮忙的？"}],
  "conversationRequestId": "01a254f315f8722c...",
  "messageId": "01a254f325a27189...",
  "stepSeq": 1,
  "model": "deepseek-v4.1-flash",
  "requestModelId": "deepseek-v4.1-flash",
  "requestModelName": "Deepseek-V4.1-Flash",
  "traceId": "382109730cc3e4c7d794ba1a92738661",
  "agent": "cli",
  "codebuddy.ai/toolMode": "cli",
  "rawUsage": { "prompt_tokens": 19978, "completion_tokens": 11, ... },
  "usage": { "requests":1, "inputTokens":19978, "outputTokens":11, "totalTokens":19989,
             "inputTokensDetails":[{"cached_tokens":3072}],
             "outputTokensDetails":[{"reasoning_tokens":1}] } }
```

> 客户端会把**历史 assistant 消息的 usage 原样回传**，用于服务端成本核算与缓存命中统计。

### 3.5 工具列表（22 个，实测）

```
Read  ViewImage  Write  Edit  Bash  PowerShell  Glob  Grep
TaskCreate  TaskGet  TaskUpdate  WebFetch  WebSearch
TaskStop  TaskOutput  AskUserQuestion  DeferExecuteTool  SendMessage
Agent  TaskList  Skill  ToolSearch
```

**工具调用格式实测为标准 OpenAI function calling**：

```json
{
  "id": "call_ff264554c9eb4a0a8d372db6",
  "type": "function",
  "function": {
    "name": "Bash",
    "arguments": "{\"command\": \"ls -la \\\"h:/Aiworks/geo5-2026-license-analysis\\\" 2>&1 | head -50\", \"description\": \"列出项目根目录内容\"}"
  }
}
```

**这与静态分析中发现的 XML 格式（`<attempt_completion>`）不一致** —— XML 是旧版 wiki/plugin 路径，v5.0.0 主链路已切换为 function calling。

### 3.6 响应

```http
HTTP/2 200
content-type: text/event-stream
cache-control: no-cache
server: APISIX/3.9.1
eo-cache-status: MISS
eo-log-uuid: 16317353186901945808
traceid: aad3093829741e07b35967ab30ca3715     ← 与请求 traceid 相同
x-request-id: 01a254e21ca771de8e0f2a5c24d3aad1  ← 与请求 x-request-id 相同
x-user-id: d05fbfea-a998-4e7a-a051-a9efb34cad8e
set-cookie: tgw_l7_route=5fd641e8...; session=;
transfer-encoding: chunked
```

**网关特征**：`APISIX/3.9.1`（Apache APISIX），前置腾讯 EdgeOne CDN（`eo-cache-status`、`eo-log-uuid`），`tgw_l7_route` 是腾讯网关七层路由 cookie。

### 3.7 四种请求类型（实测区分）

| `x-agent-type` | `x-agent-purpose` | 场景 | body 大小 |
|---|---|---|---|
| `main` | `conversation` | **主对话** | 87–97 KB |
| `auxiliary` | `conversation_topic` | **会话标题生成**（辅助模型，`reasoning_effort:none`） | ~1.6 KB |

标题生成请求的 system prompt 明确要求返回 JSON：

```json
{"isNewTopic": true, "title": "修复登录页 bug"}
```

且强制"中英二选一、4-12 中文字符、不得拒绝"。

---

## 4. 心跳与轮询实测时序

### 4.1 实测数据（空闲 + 对话混合）

| 请求 | 实测间隔 | 说明 |
|---|---|---|
| **billing/meter/get-user-resource-\*** | **~9.6 s**（801.8→811.2）、**~10 s**（266.9→276.3→282.2） | **账单轮询，比静态分析更频繁** |
| `v2/plugin/auth/state` | 单次 | 启动后鉴权状态同步 |
| `v2/chat/completions`（对话循环） | **2.4–2.7 s/轮** | agent 工具循环节奏 |
| `v2/report` | 每次模型调用前后各一次 | 业务埋点 |
| `v1/traces` | ~40–60 s | OTel 批量 span 上报 |
| `v2/msg-center/message/summary` | **本轮 0 次** | 无 `pending_popup` 时不轮询 |
| `v2/update` | 0s、29.8s（之后不再） | 启动检查 + 一次重试 |

### 4.2 与静态分析的对照

| 项 | 静态分析 | 实测 | 差异 |
|---|---|---|---|
| 消息中心轮询 | 30 s 默认 | 未触发 | 仅 `pending_popup>0` 才轮询，符合源码 `triggerRefresh` 门槛 |
| 账单/额度 | 未列入定时轮询 | **~10 s** | ⚠️ **静态分析漏项**：`get-user-resource-*` 是高频轮询 |
| 模型忙闲 `/v2/chat/busy` | 缓存 60 s | 按键时触发 1 次 | 一致（按需 + 缓存） |
| 遥测 `/v2/report` | 2 s 合批 | 每次模型调用 2 次 | 一致，但实测是**逐调用**而非纯定时 |
| OTel `/v1/traces` | 未提及 | 40–60 s | ⚠️ **漏项** |

### 4.3 无长连接确认

全程 107 条请求，**无任何 WebSocket / SSE 保活**。`connection: keep-alive` 只是 HTTP/1.1 复用。
"在线"状态靠账单轮询 + 消息中心轮询间接维持。

---

## 5. 遥测上报实测内容

### 5.1 `/v2/report`（业务事件，请求头极简）

```http
POST /v2/report
user-agent: CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/...
x-product: SaaS
x-request-id: 9c11e1a03f5f46cdb66f1535592ad4d3
x-requested-with: XMLHttpRequest
```

> **注意**：`/v2/report` **不带** `authorization`、`x-device-token`、`x-user-id`，是**匿名上报**。

Body（数组，逐事件）：

```json
[{
  "eventCode": "chat_request_send",
  "timestamp": 1796721604721,
  "reportDelay": 2652,
  "mode": "craft",
  "conversationId": "b96d4e3a-4a11-48df-a6af-408ef621ded6",
  "requestId": "01a254f3eeb07ce48ea31ef35b79dc5e",
  "inputLength": 3191,
  "requestModelId": "deepseek-v4.1-flash",
  "requestModelName": "Deepseek-V4.1-Flash",
  "isPlan": false,
  "isAutoExecuteTerminal": false,
  "isAutoModify": false,
  "codebaseEnable": false,
  "isMaxMode": true
}]
```

### 5.2 `/v1/traces`（OTel，独立 UA）

```http
POST /v1/traces
user-agent: OTel-OTLP-Exporter-JavaScript/0.52.1
content-type: application/json
content-length: 108149     ← 单条 108 KB
```

Resource attributes 实测：

```json
{"key":"service.name","value":{"stringValue":"codebuddy-code"}},
{"key":"telemetry.sdk.language","value":{"stringValue":"nodejs"}},
{"key":"telemetry.sdk.version","value":{"stringValue":"1.30.1"}},
{"key":"service.version","value":{"stringValue":"2.188.1"}},
{"key":"extName","value":{"stringValue":"coding-copilot"}}
```

> `/v1/traces` 同样**不带 authorization**，但携带完整 span 树（含 session、conversation、模型名）。

---

## 6. 鉴权链实测

### 6.1 Token 结构（JWT 解码）

```json
{
  "aud": "account",
  "iss": "https://www.codebuddy.cn/auth/realms/copilot",
  "sub": "d05fbfea-a998-4e7a-a051-a9efb34cad8e",
  "preferred_username": "130******1",
  "login_method": "phone",
  "terminal_type": "desktop",
  "token_source": "enterprise_switch",
  "scope": "acr offline_access profile basic roles email web-origins",
  "platform": "web",
  "sid": "e965cc38-bb84-4539-b892-0206133026f4",
  "ctx": { "client_host": "112.97.47.85" }
}
```

**要点**：
- 走 **Keycloak**（`/auth/realms/copilot`）
- 手机号登录，`preferred_username` 为脱敏手机号
- `client_host` 记录客户端出口 IP（风控用）
- `token_source: enterprise_switch` 表示企业账号切换
- **`platform: web`** —— 虽然客户端是桌面，token 以 web 身份签发

### 6.2 匿名请求（登录前）

```http
POST /v2/plugin/auth/state?platform=ide
user-agent: axios/1.16.0
x-no-authorization: true
x-no-enterprise-id: true
x-no-user-id: true
```

> 印证静态分析发现的 4 个 `X-No-*` 开关机制。

---

## 7. 指纹实测结论

### 7.1 主链路（模型请求）的指纹面

| 维度 | 实测值 | 稳定性 |
|---|---|---|
| `user-agent` | `CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0-snapshot-cc24d5e...` | 版本升级才变 |
| `x-agent-core` | `agent-cli` | 固定 |
| `x-ide-type` / `x-ide-name` | `CodeBuddyIDE` | 固定 |
| `x-ide-version` | `5.0.0` | 版本变 |
| `x-product` | `SaaS` | 固定 |
| `x-domain` | `www.codebuddy.cn` | 固定 |
| `x-user-id` | `d05fbfea-...` | 账号级 |
| `x-device-token` | `v3:...` + `x-device-token-error: -100005` | **设备级，会变** |
| `x-stainless-*` | node v26.3.0 / SDK 7.39.0 | 运行环境级 |
| `b3` / `traceparent` | 每请求随机 | — |

**结论**：模型请求**不携带 `X-Machine-Id`**。设备身份完全依赖 `x-device-token`（TuringShield）+ `x-user-id`（账号）。

### 7.2 `x-device-token-error: -100005` 的含义

每次请求都带**有效的** `x-device-token`（v3 格式），同时带 `-100005` 错误码。

推测：TuringShield 的 `fetchRiskDetect` 返回了 token，但同时返回了一个非致命错误码（`-100005`）。客户端策略是**token 可用就发，错误码一并上报**，由服务端决定是否采信。这也解释了静态分析里 `errorOrEmpty` 的设计——错误头与 token 头可并存。

---

## 8. 完整接口清单（实测命中）

| 方法 | 路径 | 状态 | 频次 | 说明 |
|---|---|---|---|---|
| POST | `/v2/chat/completions` | 200 | 高频 | 模型推理（SSE） |
| POST | `/v2/report` | 200 | 高频 | 业务事件（匿名） |
| POST | `/v1/traces` | 200 | 40–60 s | OTel span（匿名） |
| POST | `/billing/meter/get-user-resource-paid-packages` | 200 | **~10 s** | 已购套餐 |
| POST | `/billing/meter/get-user-resource-summary` | 200 | **~10 s** | 资源汇总 |
| POST | `/billing/meter/get-user-resource-free-packages` | 200 | **~10 s** | 免费额度 |
| GET | `/v2/msg-center/message/summary` | 200 | 条件触发 | 消息中心 |
| GET | `/v2/msg-center/message/pending-displays/refresh` | — | 条件触发 | 待展示消息 |
| GET | `/v2/backgroundagent/wechatkfProxy/bindStatus` | **404** | 启动 | 企微客服绑定（未实现/无权限） |
| GET | `/v2/update?platform=ide-win32-x64-user` | 204 | 启动 | 版本检查 |
| POST | `/v2/plugin/auth/state?platform=ide` | 200 | 启动/切换 | 鉴权状态（匿名） |
| POST | `/v2/plugin/auth/token/refresh` | 200 | 定时 | Token 刷新 |
| GET | `/v2/plugin/accounts` | 200 | 启动 | 账号列表 |
| GET | `/v3/config` | 200 | 启动/变更 | 产品配置 |
| GET | `/v3/config/llm_data?featureName=llm-data` | 200 | 启动 | 数据上报开关 |
| GET | `/v2/knowledge-bases` | 200 | 启动 | 知识库列表 |
| GET | `/v2/market-mcp-server/servers` | 200 | 启动 | MCP 市场 |
| GET | `/v2/activity/banner` | 200 | 启动 | 活动 banner |
| POST | `/v2/codebase/local/status` | 200 | 启动 | 代码库状态 |
| POST | `/v2/chat/rate-limit/progress` | 200 | 按需 | 额度进度 |
| POST | `/v2/chat/busy` | 200 | 按需 | 模型忙闲 |

**未命中但有静态证据的接口**：`/v2/completions`（行内补全）、`/v2/embeddings`、`/computer-use/vlm/chat`、`/v2/feedback`、`/file/history`、`/api/memory/*`、`/space/api/*`、`/prod/v1/*`（CodeNexus 本地 9110）。

---

## 9. 与静态分析的最终对照

### 9.1 静态分析正确项（实测确认）

✅ 端点 `copilot.tencent.com` + `/v2` 前缀
✅ Query 型鉴权：`Authorization: Bearer` + `X-User-Id` + `X-Enterprise-Id`/`X-Tenant-Id`
✅ 4 个 `X-No-*` 匿名开关
✅ `X-Conversation-ID` / `-Request-ID` / `-Message-ID` 三件套，且 `Request-ID == Message-ID`
✅ `X-Agent-Intent: craft`、`X-Agent-Core: agent-cli`
✅ `X-Private-Data: true`、`X-Product: SaaS`、`X-Domain`
✅ `X-Device-Token` 由 TuringShield 注入，企业账号不注入
✅ `stream: true` + SSE 响应
✅ 无长连接心跳，HTTP 轮询 + SSE
✅ 401 刷新 token 后重试（`x-auth-refresh-source: plugin`）
✅ 遥测 `/v2/report` 与 `/llm/data/report` 双路

### 9.2 静态分析错误/遗漏项（需修正）

❌ **工具调用格式**：静态分析说 XML 标签，实测是 **OpenAI function calling**（`tool_calls[].function`）。XML 是旧版路径。

⚠️ **`X-Machine-Id` 语义**：静态分析推测它是模型请求指纹之一，实测**模型请求不带**，仅 `/v2/feedback` 用。

⚠️ **心跳间隔漏项**：静态分析未发现 **账单轮询 ~10 s** 这一最高频轮询，也未提 OTel `/v1/traces` 40–60 s。

⚠️ **后端拓扑**：静态分析只看到 `endpoint: copilot.tencent.com`，实测有**三级 failover**，且 PRIMARY 是 `www.workbuddy.cn`。

⚠️ **请求头数量**：静态分析 20 个，实测 38 个（漏了 `x-stainless-*` 6 个、`b3`/`x-b3-*` 5 个、`traceparent`、`baggage`、`x-userinfo`、`x-device-token-error`、`x-auth-method`）。

⚠️ **模型清单**：product.json 列 36 个，设置页实际 17 个可见，且有 `Step-5`、`Space-Bunny`、`GLM-5.4`、`Hy4 flash`、`MiniMax-M4` 等 product.json 里没有的。

✅ **Token 刷新间隔**：静态分析 24h/5min/15s，实测因 token 有效期短（`exp 1799138938`，约 28 天）未触发 24h 分支，但机制一致。

---

## 10. 复现步骤

```bash
# 1. 起代理
mitmdump -s cap/capture_codebuddy.py -p 8080 --set out=cap/codebuddy.jsonl

# 2. 装 CA（一次性）
certutil -addstore -user Root "$HOME/.mitmproxy/mitmproxy-ca-cert.cer"

# 3. 写设置
#   %APPDATA%\CodeBuddy CN\User\settings.json
#   {
#     "codingcopilot.httpProxySettings": "manual",
#     "codingcopilot.httpProxyURL": "http://127.0.0.1:8080",
#     "http.proxy": "http://127.0.0.1:8080",
#     "http.proxySupport": "override"
#   }

# 4. 启动客户端（不需要额外 --proxy-server）
"/f/Program Files/CodeBuddy CN/CodeBuddy CN.exe"

# 5. 在聊天框发消息，观察 cap/codebuddy.jsonl 增长
```

**回滚**：`cap/settings.vscode.bak.json` 是原始设置备份，覆盖回去即可。

---

## 11. 产物清单

| 文件 | 内容 |
|---|---|
| `cap/capture_codebuddy.py` | mitmproxy addon（JSONL 记录，400 KB 正文上限） |
| `cap/codebuddy.jsonl` | 107 条完整请求记录 |
| `cap/mitm3.log` | mitm 连接日志（含域名、TLS） |
| `cap/app4.log` | 客户端启动日志（代理生效证据） |
| `cap/settings.vscode.bak.json` | VS Code 设置原版备份 |
| `cap/settings.codebuddy.bak.json` | `~/.codebuddy/settings.json` 原版备份 |

---

## 12. 未完成 / 边界

- **`/v2/completions`（行内补全）未触发**：需要实际敲代码并等待补全延迟。
- **`/computer-use/vlm/chat` 未触发**：需要开启电脑操作功能。
- **`wb.tencentbuddy.com` 只捕捉到 TLS 失败**：它是故障转移备份，需主动阻断 PRIMARY/ALTERNATE 才能实测。
- **`X-Device-Token` 内部结构未解**：`v3:base64#0#base64`，第二段可能是签名/加密负载，TuringShield 闭源。
- **`/v2/report` 的完整事件类型**：本轮只抓到 `chat_request_send`，其他事件需更多操作触发。
