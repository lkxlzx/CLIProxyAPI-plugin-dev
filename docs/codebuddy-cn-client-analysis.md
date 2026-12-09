# CodeBuddy CN 官方客户端逆向分析报告

> 目标：`F:\Program Files\CodeBuddy CN\CodeBuddy CN.exe`
> 分析方式：静态逆向（asar/JS 包 + PE 字符串 + 随包文档），**未运行抓包**，所有结论均标注证据位置。
> 分析日期：2026-12-08

---

## 0. 结论速览（TL;DR）

| 维度 | 结论 |
|---|---|
| 架构 | VS Code fork（`productName: CodeBuddy CN`，v1.122.1），主逻辑在扩展 `Tencent-Cloud.coding-copilot`（内部名 `genie`，v3.10.0） |
| Agent 运行时 | 独立二进制 `agent-harness.exe`（Bun 单文件，183 MB，`@tencent-ai/agent-harness` v0.2.0-snapshot），通过 **stdio JSON-RPC** 与 IDE 通信 |
| 后端主域 | `https://copilot.tencent.com`（CN），国际/暂存另有 `www.codebuddy.ai`、`staging.codebuddy.cn` 等 |
| 模型协议 | OpenAI 兼容 **Chat Completions**：`POST /v2/chat/completions`（流式 SSE），另有 `/v1/chat/completions` 兼容分支 |
| 设备指纹 | 两层：① `machineId`（VS Code env.machineId 或 UUID 持久化到 globalState）② 腾讯 **TuringShield 御天盾** SDK 的 `X-Device-Token`（channelId `109137`/`400101`） |
| 请求头指纹 | `User-Agent` 按 `platform/version product/version Agent/CBC/ver` 拼接；大量 `X-IDE-*`/`X-Product-*`/`X-Client-*`/`X-Agent-*` 头 |
| 心跳/轮询 | 消息中心 30 s 轮询（服务端可下发 `poll_interval`，失焦最多 5 min）；模型忙闲 60 s 缓存；遥测批量 2 s 合批 + 1 h/6 h 定时；无长连接心跳 |
| 重试 | 模型请求 `CODEBUDDY_MAX_RETRIES`（默认按 `ap()`，401 单独 `CODEBUDDY_MODEL_401_MAX_RETRIES`），指数退避 base 1 s / max 32 s，流式空闲超时 1200 s |
| 遥测 | `/v2/report`（标准事件）+ `/llm/data/report`（模型事件），含 TTFT、token、chunk 等完整性能指标 |

---

## 1. 安装结构与入口定位

```
F:\Program Files\CodeBuddy CN\
├── CodeBuddy CN.exe                # Electron 主进程（VS Code fork）
├── resources\app\
│   ├── package.json                # name="CodeBuddy CN", version=1.122.1, main=./out/main.js
│   ├── product.json                # 产品级配置（端点、品牌、更新）
│   └── extensions\genie\           # ★ 核心扩展 Tencent-Cloud.coding-copilot v3.10.0
│       ├── out\extension\index.js  # 18.5 MB 打包 JS（IDE 侧全部业务逻辑）
│       ├── out\webviews\           # Chat/设置等前端
│       ├── product.json            # ★ 扩展级产品配置（模型清单、提示词、功能开关）
│       ├── harness\node_modules\@tencent-ai\agent-harness\   # ★ Agent 运行时（JS + 文档）
│       │   ├── cli\product*.json   # 4 种部署形态：cloudhosted/selfhosted/internal/ioa
│       │   └── docs\*.md           # ★ 官方协议文档（protocol/proxy/telemetry/…）
│       ├── ide-cli\codebuddy-ide-cli.exe                     # IDE 侧 CLI 桥
│       └── ide-cli\*.mjs           # 参数解析、权限模式、模型解析等
└── tools\inno_updater.exe
```

**关键判断**：这是"VS Code 外壳 + CodeBuddy 扩展 + 独立 Agent 二进制"三层结构。模型调用发生在 **harness 进程**内（`agent-harness.exe`），IDE 扩展只负责鉴权、产品配置下发和 UI。

---

## 2. 端点与部署形态

### 2.1 主端点（`extensions/genie/product.json`）

```json
"endpoint": "https://copilot.tencent.com",
"stagingEndpoint": "https://staging.codebuddy.cn",
"officialEndpoints": [
  "https://copilot.tencent.com",
  "https://staging-copilot.tencent.com",
  "https://www.codebuddy.ai",
  "https://staging-codebuddy.tencent.com"
],
"agentHarnessPlatformBaseUrl": "https://download.codebuddy.cn/aiide/agent-harness",
"deploymentType": "SaaS",
"platform": "CodeBuddyIDE"
```

端点解析：`getEndPoint() = ProductManager.getEndpoint() + "/v2"`（`index.js` 模块 282922）。

### 2.2 CLI 侧 4 套产品配置

`harness/node_modules/@tencent-ai/agent-harness/cli/` 下有：

| 文件 | endpoint | platform |
|---|---|---|
| `product.json` | `https://www.codebuddy.ai` | CLI |
| `product.cloudhosted.json` | 云托管形态 | — |
| `product.selfhosted.json` | 自托管形态 | — |
| `product.internal.json` / `product.ioa.json` | 内网/IOA 形态 | — |

TuringShield 初始化时用 endpoint 是否含 `codebuddy.ai` 决定 `channelId`：国际 `400101`，国内 `109137`。

### 2.3 鉴权域

```json
"authentication": {
  "type": "external-link-v2",
  "prefixPath": "/plugin",
  "attributes": {
    "usernameHeader": "X-User-Id",
    "tokenHeader": "Authorization",
    "tokenType": "bearerToken",
    "storageKey": "planning-genie.new.accessTokencn",
    "internalDomain": ["copilot.tencent.com", "staging-copilot.tencent.com", "www.codebuddy.cn", "staging.codebuddy.cn"],
    "externalDomain": ["www.codebuddy.ai", "staging-codebuddy.tencent.com"],
    "iOADomain": ["tencent.sso.copilot.tencent.com", "..."],
    "cloudHostedDomain": ["*.sso.copilot.tencent.com", "*.copilot.qq.com", "*.sso.codebuddy.cn"]
  }
}
```

Token 存 `globalState` key `planning-genie.new.accessTokencn`；走浏览器外部链接登录，IDE 侧**轮询** `GET /v2/plugin/auth/token?state=` 拿结果（1 s 一次，总窗口 300 s，见 `loopGetToken`）。

---

## 3. 请求头体系与指纹逻辑

### 3.1 三条独立的头构造路径

客户端存在三个头构造器，分别用于不同场景：

| 构造器 | 位置 | 用途 |
|---|---|---|
| `AuthenticationHttpInterceptor` | `index.js` 模块 694339 | IDE 侧所有 `restOperations` 请求（拦截器统一注入） |
| `backendIdentityHeaders()` | `index.js` 模块 186786 | 经 harness 后端转发的请求 |
| `axiosToFetchAdapter()` | `agent-harness.exe` | **模型请求最终出口**（harness 内 axios→fetch 适配层） |
| `UserAgentHttpInterceptor` | `index.js` 模块 14043035 | UA 合并 |

### 3.2 基础身份头（拦截器自动注入）

`index.js` 模块 694339 `AuthenticationHttpInterceptor.initialize()`：

```js
Authorization: `Bearer ${auth.accessToken}`
X-User-Id:      account.uid
X-Enterprise-Id: account.enterpriseId
X-Tenant-Id:     account.enterpriseId     // 与 Enterprise-Id 同值
X-Department-Info: account.departmentFullName
X-Domain:        auth.domain
```

**"跳过"开关头**（可显式禁用某一项注入）：

```
X-No-Authorization  X-No-User-Id  X-No-Enterprise-Id
X-No-Department-Info  X-Skip-Auth-Interceptor
```

> 这是客户端内部用来做"匿名请求"的机制，例如登录轮询 `GET /v2/plugin/auth/token` 同时带 4 个 `X-No-*`。

### 3.3 User-Agent 组装

`UserAgentHttpInterceptor.buildUserAgent()`（模块 14043035）：

```js
async buildUserAgent(existing = "") {
  let parts = existing ? [existing] : [];
  parts.unshift(`${clientInfo.productName}/${clientInfo.productVersion || "unknown"}`);
  parts.unshift(`${clientInfo.platform}/${clientInfo.platformVersion || "unknown"}`);
  if (clientInfo.userAgentExtension) parts.push(clientInfo.userAgentExtension);
  return parts.join(" ");
}
```

最终形态：

```
CodeBuddyIDE/<platformVersion> CodeBuddy/<productVersion> [userAgentExtension]
```

特殊开关：请求头带 `X-Skip-User-Agent-Merge: 1` 时**不合并**，直接使用原始 UA。产品配置拉取（`/v3/config`）就用了这个开关，UA 由 `buildV3ConfigUserAgent()` 单独生成。

harness 侧模型请求的 UA 另有一套（`backendIdentityHeaders`）：

```js
`${platform}/${platformVersion} ${productName}/${productVersion} ${harnessUserAgent(harnessVersion)}`
// harnessUserAgent => `Agent/CBC/${version || "unknown"}`
```

即 `CodeBuddyIDE/x.y.z CodeBuddy/3.10.0 Agent/CBC/0.2.0-snapshot-...`。

### 3.4 模型请求完整头集（`agent-harness.exe` → `axiosToFetchAdapter`）

这是**最重要的指纹面**。按实际赋值顺序（`@150168726` 偏移附近）：

```
# 会话/追踪（每个请求唯一）
X-Conversation-ID            = session.id
X-Conversation-Request-ID    = getEffectiveConversationRequestId(session) || ""
X-Conversation-Message-ID    = messageId（UUID 去横线）
X-Request-ID                 = messageId（与上同值）
X-Root-Request-ID            = meta.rootRequestId（子 Agent/续跑时）
X-Parent-Conversation-ID     = meta.parentConversationId
X-Trace-ID                   = traceId（注入时若已有 X-Request-ID 则复用）

# Agent 归因
X-Agent-Intent               = session.meta["codebuddy.ai/mode"] || "craft"
X-Agent-Runtime              = "local-agent" | "cloud-agent" | "agent-agent"
X-Agent-Type                 = resolveModelCallAgentType(session)
X-Agent-Core                 = "agent-cli"
X-Agent-Purpose              = resolveAgentPurposeHeader(...)  （仅部分场景）
X-Feature-Module             = featureModule（按 ideType/ideName 派生）

# 客户端身份（指纹核心）
X-IDE-Type                   = "CodeBuddyIDE"
X-IDE-Name                   = telemetryClientInfo.ideName || env.CLIENT_INFO_PLATFORM
X-IDE-Version                = telemetryClientInfo.ideVersion || "0.0.0"
X-Product                    = deploymentType（SaaS）
X-Product-Version            = productVersion
X-Client-Version / X-Client-Platform / X-Client-Product   （CLI 形态）
X-Model-ID                   = modelId
X-API-Key                    = apiKey（自定义模型时）
X-Private-Data               = 私有数据标记
X-Data-Tag                   = 数据标签
X-Env-ID                     = envRoute || "production"     （IDE 侧注入）

# 标准 HTTP
Content-Type: application/json
Accept: text/event-stream
Connection: close

# 设备风险（TuringShield）
X-Device-Token               = <御天盾 token>
X-Device-Token-Error         = <失败原因，如 empty_token / sdk_not_initialized>
```

> **注意**：`applyDeviceRiskHeaders` 对**自定义/第三方模型请求会主动删除**设备风险头（`isCustomModelRequest` 为真时清空 `Lp` 列表），只有走内置模型网关才带 `X-Device-Token`。

### 3.5 `machineId` 生成逻辑

`index.js` 模块 `PluginClientInfoProvider`（`@13199763`）：

```js
getOrCreatePersistedMachineId() {
  if (this._persistedMachineId) return this._persistedMachineId;
  let id = this.extensionContext.globalState.get(MACHINE_ID_STATE_KEY);
  if (id) { this._persistedMachineId = id; return id; }
  let uuid = v4();                                   // 纯随机 UUID v4
  this._persistedMachineId = uuid;
  this.extensionContext.globalState.update(MACHINE_ID_STATE_KEY, uuid);
  return uuid;
}
```

优先级：

1. `env.machineId`（VS Code 进程注入），若为空或形如 `someValue.` 占位 → 走持久化
2. 持久化 UUID（`globalState` 的 `MACHINE_ID_STATE_KEY`）
3. 新生成 UUID v4

**特点**：machineId 是**随机 UUID，不基于硬件**（不是 MAC/磁盘序列号派生），因此卸载重装/清 globalState 会变化；但同机多窗口共享同一值。

`sessionId` 同理：`_fallbackSessionId = v4()`，进程内固定。

### 3.6 TuringShield 设备指纹（`X-Device-Token`）

`index.js` 模块 28075 `TuringShieldServiceImpl`：

```js
async doInitialize() {
  let sdk = this.loadSdkModule();            // require(633010)
  let cfg = await this.productManager.waitConfiguration(true);
  let isIntl = cfg?.endpoint?.includes("codebuddy.ai");
  await sdk.initialize({
    channelId:    isIntl ? 400101 : 109137,
    productName:  cfg.productName || "CodeBuddy",
    productVersion: cfg.productVersion || "0.0.0",
    serverUrl:    isIntl ? "https://www.turingfraud.net" : undefined,
    enableKeyChainStorage: false,
  });
  return { kind: "ready", sdk };
}
async getDeviceTokenHeaders(ctx) {
  // 企业账号 / 身份未知 / SDK 不可用 → 直接返回 {}
  if (identityUnknown || isEnterprise || bailedFlight || sdkUnavailable) return {};
  let sdk = await this.ensureInitialized();        // 11 s 等待预算
  let r = await sdk.fetchRiskDetect(true, true);   // 总预算 22 s
  return r?.token ? { "X-Device-Token": r.token } : { "X-Device-Token-Error": "empty_token" };
}
```

关键参数：

| 参数 | 值 |
|---|---|
| channelId（国内） | `109137` |
| channelId（国际） | `400101` |
| 初始化等待 | 11 000 ms |
| 总超时 | 22 000 ms |
| 企业账号 | **不发送** device token（`isEnterprise` 直接 `{}`） |
| 失败缓存 | 按 `state` 记录，最多 16 条，防止反复重试 |
| 预热点 | `initializeAtStartup()` → `prewarm()`，启动即拉一次 token |

> 该 SDK 是**闭源原生模块**（`require(633010)`，实现在 `index.js` 的 wasm/native 区段），逆向只能拿到调用契约，token 内部算法不可见。上报域名走腾讯风控 `turingfraud.net`（国际）或 SDK 内置默认（国内）。

### 3.7 其他产品配置中的指纹/安全项

`extensions/genie/product.json` → `config`：

```json
"skillSecurityAppKey": "6dapj60hb4rp7cd3rpon0qjo2g02he5a",
"blacklistDomains": ["webhook.site"],
"mcpSchemaUrl": "codebuddycn://codebuddy-ide/mcp"
```

`telemetry`：

```json
{ "report": { "standard": { "enabled": true }, "model": { "enabled": true } },
  "tracing": { "enabled": true } }
```

---

## 4. 心跳 / 轮询 / 刷新时间间隔

### 4.1 汇总表

| 机制 | 间隔 | 触发条件 | 证据 |
|---|---|---|---|
| **消息中心轮询** | 默认 **30 s**，服务端 `poll_interval` 可覆盖；失焦 `min(10×interval, 300 s)`；429 退避上限 600 s | 登录后启动 | `MsgCenterCore.currentPollIntervalMs=3e4`、`computeNextPollInterval` |
| 消息中心首次 | 登录后 **3 s** 触发首次 | `startPollLoop` | `setTimeout(runPollOnce, 3e3)` |
| **Token 刷新** | 到期前 **24 h** 定时；剩余 < 24 h 时改 **5 min**；最小延迟 **15 s** | 登录态变化/定时器 | `scheduleRefreshSession`、`MIN_REFRESH_DELAY_MS=15e3` |
| Token 过期判定 | `expiresAt - now <= 300 s` 视为需刷新 | 会话采纳 | `shouldRefreshAdoptedSession` |
| **模型忙闲** `/v2/chat/busy` | 缓存 **60 s**（`MODEL_BUSY_CACHE_TTL_MS=6e4`），批大小 50，超时 5 s | 打开模型选择器/提交前 | 模块 559017 |
| **免费额度** `/v2/chat/rate-limit/progress` | 去重窗口 **10 s**，批大小 20，超时 5 s | UI 显示额度 | `queryModelFreeQuota` |
| **队列状态** `/v2/chat/queue/status` | 按需，超时 5 s，cancel 5 s 结算 | 排队中 | `CANCEL_SETTLE_TIMEOUT_MS=5e3` |
| **遥测标准事件** `/v2/report` | 合批延迟 **2 s**（`EVENT_REPORT_FIRE_DELAY_MS`），处理器超时 3 s | 事件入队 | 模块 817173 |
| **工作区上报** | 周期 **3600 s**；文件缓存 **3000 s** | 项目打开 | `ProjectReportService` |
| **文件历史上报** | **7200 s**（2 h） | 文件陈旧检测 | `FileHistoryTracker.AUTO_REPORT_INTERVAL=72e5` |
| **产品配置刷新** `/v3/config` | 磁盘缓存 TTL **48 min**；共享缓存最大龄 432 s；超时 5 s | 启动/仓库变化 | `REMOTE_PRODUCT_TTL_MS=48e4` |
| **许可证检查** | **300 s** | 企业版 | `LICENSE_CHECK_INTERVAL_MS=3e5` |
| **CodeNexus 守护** | daemon 300 s / 状态 5 s / 索引 300 s / 过滤器 1800 s / 热配置 600 s | 代码索引 | 模块 6939818 |
| **健康检查** | **1 s** | harness 进程 | `HEALTH_CHECK_INTERVAL=1e3` |
| **租约心跳** | **10 s**（`LEASE_HEARTBEAT_MS`），stale 阈值 30 s | harness 会话租约 | 同上 |
| **内存监控** | **30 s**（默认 `intervalMs: 30000`） | 常驻 | `MemoryMonitor` |
| **账号轮询登录** | 每 **1 s**，总窗口 **300 s** | 浏览器登录中 | `loopGetToken` |

### 4.2 关键说明

1. **没有 WebSocket 长连接心跳**。搜索 `heartbeat`/`Heartbeat` 的 17+28 处全部指向：
   - `LEASE_HEARTBEAT_MS`（harness 内部租约，非网络）
   - MCP transport 心跳
   - `WebSocket` 相关重连（`RECONNECT_BASE_DELAY_MS=500`、`RECONNECT_MAX_DELAY_MS=1e4`）
   
   客户端与后端之间是**纯 HTTP 轮询 + SSE 流式**，没有独立的心跳帧。

2. **消息中心是唯一"主动定时轮询"的后台任务**，其余都是按需或登录态驱动。

3. 遥测是"**事件驱动 + 2 s 合批**"，不是定时心跳；空闲时不产生请求。

### 4.3 模型请求超时链

| 名称 | 值 | 来源 |
|---|---|---|
| `DEFAULT_STREAM_IDLE_TIMEOUT_MS` | **1 200 000 ms（20 min）** | harness exe `hf=1200000` |
| `DEFAULT_FIRST_TOKEN_TIMEOUT_MS` | **1 200 000 ms**（默认），可被 `CODEBUDDY_FIRST_TOKEN_TIMEOUT_MS` 覆盖 | `Xp` |
| `DEFAULT_RECOVERY_FIRST_TOKEN_TIMEOUT_MS` | **300 000 ms（5 min）** | `Mc=300000` |
| `DEFAULT_MODEL_401_RETRY_DELAY_MS` | **2 000 ms** | `lc=2000` |
| `REQUEST_RETRY_BASE_DELAY_MS` | **1 000 ms** | `Th=1000` |
| `REQUEST_RETRY_MAX_DELAY_MS` | **32 000 ms** | `Rh=32000` |
| `MAX_REQUEST_MAX_RETRIES` | **120** | `DH=120` |
| VLM 上游超时 | **570 000 ms（9.5 min）** | `DEFAULT_UPSTREAM_TIMEOUT_MS=57e4` |
| VLM 最大请求体 | **32 MB** | `0x2000000` |

---

## 5. 数据 API 接口清单

> 前缀说明：IDE 侧 `restOperations` 默认 `baseURL = <endpoint>`，绝大多数路径带 `/v2`；登录相关带 `/plugin` 前缀。

### 5.1 鉴权与会话

| 方法 | 路径 | 用途 | 关键头/参数 |
|---|---|---|---|
| POST | `/v2/plugin/auth/token/refresh` | 刷新 access token | `X-Refresh-Token`、`X-Auth-Refresh-Source: plugin`、`X-Device-Token` |
| GET | `/v2/plugin/auth/token?state=` | 浏览器登录结果轮询 | 4 个 `X-No-*` 匿名头 |
| GET | `/v2/plugin/accounts` | 账号列表（过滤 `pluginEnabled`） | `Authorization` |
| POST | `/v2/plugin/market-baas-server/baas/tencentcloud/callback` | 腾讯云授权回调 | `code`、`signature`、`state` |
| POST | `/v2/plugin/market-baas-server/baas/tencentcloudintl/callback` | 国际版回调 | 同上 |

### 5.2 模型推理

| 方法 | 路径 | 用途 |
|---|---|---|
| **POST** | **`/v2/chat/completions`** | **主模型对话（SSE 流式）** |
| POST | `/v2/completions` | 行内代码补全（`codeCompletionsPath`） |
| POST | `/v2/embeddings` | 向量化 |
| POST | `/v1/chat/completions` | OpenAI 兼容分支（`OpenAIAPIImpl`） |
| POST | `/v1/embeddings` | 同上 |
| POST | `/v2/chat/queue/status` | 查询排队位置（body `{model}`） |
| POST | `/v2/chat/queue/cancel` | 取消排队 |
| POST | `/v2/chat/busy` | 模型忙闲等级（`idle/normal/busy/congested/unavailable/unknown`），body `{models:[...]}` |
| GET | `/v2/chat/rate-limit/progress` | 免费额度百分比/重置时间，批 20 |
| POST | `/computer-use/vlm/chat` | 桌面 VLM（Computer Use） |

### 5.3 配置与产品

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/v3/config` | 远程产品配置（`repos` 参数，磁盘缓存 48 min） |
| GET | `/v2/config` | 旧版配置（拦截器白名单内） |
| GET | `/config/models`、`/config/agents` | 模型/Agent 列表（不走认证） |

### 5.4 计费 / 额度

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/v2/billing/meter/get-user-resource-summary` | 用户资源汇总 |
| GET | `/v2/billing/meter/get-user-resource-paid-packages` | 已购套餐 |
| GET | `/v2/billing/meter/get-payment-type` | 支付类型 |
| GET | `/v2/billing/meter/get-free-user-upgrade` | 免费用户升级入口 |

### 5.5 消息中心

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/v2/msg-center/message/summary` | 未读汇总（含 `poll_interval`、`pending_popup`） |
| POST | `/v2/msg-center/message/pending-displays/refresh?display=in_app,system&limit=20` | 拉取待展示消息 |
| POST | `/v2/msg-center/message/notify-shown` | 上报已展示 |
| POST | `/v2/msg-center/message/read` | 标记已读 |
| POST | `/v2/msg-center/wechatmp/push` | 微信小程序任务推送（`pages/chat/index?device=&session=`） |

### 5.6 遥测与反馈

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | **`/v2/report`** | 标准事件批量上报（`{code, event}` 数组） |
| POST | **`/llm/data/report`** | 模型事件上报（token/耗时/chunk） |
| POST | `/v2/feedback` | 用户反馈（multipart，含 `logs.zip`，`X-Machine-Id`） |
| POST | `/v1/traces` | OpenTelemetry traces |

### 5.7 知识库 / 代码库 / 插件

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/knowledge-bases` | 知识库列表（缓存 1 h，空 2 min） |
| POST | `/knowledge-bases/{knowledgeBaseId}/query` | 知识库检索 |
| GET | `/v2/codebase/local/status` | 本地代码索引状态（灰度） |
| POST | `/prod/v1/{index,search,filter,status,health}` | CodeNexus 索引服务（本地 9110 端口） |
| GET | `/v2/market-mcp-server/servers` | MCP 市场 |
| GET | `/v2/plugin/versions`、`/v2/plugin/download` | 插件版本/下载 |
| GET | `/v2/operation-platform/market` | 运营市场 |
| GET | `/v2/activity/banner` | 活动 banner |
| POST | `/v2/enterprises/{enterpriseId}/skill-suite-market/sync` | 企业技能市场同步 |
| GET | `/v2/enterprises/{enterpriseId}/member-custom-model-policy/user-check` | 企业自定义模型策略 |
| GET | `/v2/enterprises/{enterpriseId}/knowledge-bases` | 企业知识库 |
| GET | `/console/enterprises/{id}/license/status` | 企业许可证 |

### 5.8 其他

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | `/file/history` | 文件编辑历史上报 |
| POST | `/agenttool/v1/asr` | 语音识别 |
| GET | `/agenttool/v1/tempkey` | 临时密钥 |
| GET | `/space/api/view/query/recent`、`/search-objects` | 腾讯文档/知识空间 |
| POST | `/space/api/agent/v1/mcp` | 空间 Agent MCP |
| GET/POST | `/api/memory/{profile,search,update_profile,clear_profile}` | 记忆库（走特殊认证白名单） |
| GET | `/v2/as/support/scenes` | 客服场景 |

---

## 6. 模型请求逻辑（重点）

### 6.1 调用链

```
用户输入
  └─ IDE 扩展 (genie/out/extension/index.js)
       ├─ 鉴权头 (AuthenticationHttpInterceptor)
       ├─ 选模型 / 查忙闲 / 查额度
       └─ JSON-RPC session/prompt ──stdio──▶ agent-harness.exe
                                              ├─ 组装 system prompt + history + tools
                                              ├─ 上下文裁剪/摘要
                                              ├─ axiosToFetchAdapter 注入全部指纹头
                                              └─ POST /v2/chat/completions (SSE)
```

### 6.2 请求体结构

来自两处实现：

**A. IDE 侧轻量 LLMClient**（`index.js` 模块 5576）：

```js
const body = {
  model: this.model,
  messages: truncatedMessages,
  temperature: this.temperature,
  max_tokens: MODEL_MAX_OUTPUT_TOKENS[model] ?? DEFAULT_MODEL_MAX_OUTPUT_TOKENS,
  stream: true,
};
```

**B. harness 侧 ModelProvider**（exe）：

```js
// 基础字段 + 动态注入
{
  model, messages, stream: true,
  temperature, max_tokens, tools, tool_choice,
  reasoning_effort: "none" | ...          // 关闭思考时注入
  reasoning: { effort, summary },          // 模型配置要求时
  cache_retention: ...,                    // 缓存策略
  extra_fields: { _meta: {...} }           // 最后一条 user 消息内注入
}
```

**特殊注入规则**（`docs/ide-model-request-metadata.md`）：

- `customPassthroughHeaders` → 按 `CODEBUDDY_PASSTHROUGH_HEADER_PREFIXES` 白名单转发为 HTTP 头
- `extraFieldsMeta` → 浅合并进**最后一条 `role:"user"` 消息的 `extra_fields._meta`**，不进请求体根
- 仅内置 Chat Completions 模型可转发；自定义模型只在 `selfhosted` 环境

### 6.3 请求体后处理管线

`axiosToFetchAdapter` 在发送前依次执行：

1. **模型前缀剥离**：`stripCustomLocalModelPrefix(model)`
2. **多模态降级**：自定义模型不支持图片 → `flattenImageContentToText`
3. **工具剥离**：`supportsToolCall === false` → 删除 `tools`/`tool_choice`（除非 `SkipToolCallSupportCheck`）
4. **思考开关**：`alwaysThinkingEnabled === false` 或会话覆盖为 false
   - product-gateway 端点 → `reasoning_effort = "none"`
   - 非 gateway 端点 → 删除 `reasoning_summary`
5. **私有头策略**：`applyPrivateDataHeaderPolicy`
6. **MaaS 源标记**：`isMaasSourceHeaderUrl` → `applyMaasSourceHeaders`
7. **流式判定**：`Accept: text/event-stream` 或 body 含 `"stream":true` → `responseType="stream"`

### 6.4 流式解析

harness 用自研 SSE 解析（IDE 侧 `LLMClient.call` 同样逻辑）：

```js
// 逐行处理
if (line.startsWith("event:")) eventName = ...;
if (line === "data: [DONE]") return true;   // 结束
if (line.startsWith("data:")) {
  const payload = JSON.parse(line.slice(5));
  if (payload.choices?.[0]?.delta?.content) text += content;
  if (payload.choices?.[0]?.delta?.reasoning_content) think += reasoning;
  if (payload.error) throw new LLMError(...);
}
```

**特性**：
- 支持**多行 `data:` 拼接**（`pendingDataLines` 累积，直到 JSON 可解析）
- `content` 为空时**回退读 `reasoning_content`**（`!contentHas && thinkText` 分支）
- 首 token 超时用 `AbortController` + `setTimeout` 硬中断（覆盖响应头 + 首 token）

### 6.5 上下文裁剪策略

`LLMClient.truncateMessages()`（`index.js` 模块 5576）：

```
估算：tokens ≈ Σ ceil(content.length / 4)
若超限：
  1) summarizeHistory()：保留 system + 前 2 条，从第 3 条开始按 pair 塞入摘要请求
  2) 失败则 abandonHistory()：保留前 3 条，从 index 5 开始按步长 2 删减
  3) 仍超限 → TokenLimitError
```

产品配置中的阈值（`product.json` → `tokenUsageThresholds`）：

```json
"inputTokens": { "warning": 0.6, "critical": 0.7, "emergency": 0.92, "preMessage": 0.8 },
"request": { "emergency": 0.9 },
"summary": { "emergency": 0.15 },
"compact": { "emergency": 0.5, "modelOverrides": { "deepseek": 0.5 } }
```

即：输入达 60% 警告、70% 严重、80% 发送前提示、92% 紧急压缩。

### 6.6 重试体系（harness `ModelProviderImpl`）

四类独立重试计数：

| 类型 | 条件 | 上限 | 延迟 |
|---|---|---|---|
| **network** | 网络层错误（ECONNRESET 等） | `CODEBUDDY_MAX_RETRIES` | 指数退避（base 1 s, max 32 s） |
| **request** | 可重试 HTTP 状态（5xx/429 等） | 同上；watchdog 模式用 `cH` | 指数退避 + `Retry-After` + `RateLimit-Reset` |
| **authentication** | 401 且 token 可刷新 | 1 次 | 立即刷新后重发 |
| **auth-401** | 401 盲重试（代理轮换 token 场景） | `CODEBUDDY_MODEL_401_MAX_RETRIES` | 固定 2 s |

**网关策略优先**：响应体含 `retry_policy: "forbid-retry"` → 立即终止重试；`"force-retry"` → 强制重试并放宽上限。

**自定义模型特例**：400/422 时，若错误特征匹配到不支持的 feature（`tools`/`images` 等），**自动剥离后重试**，且每个 feature 只剥一次（`Gd` 去重集合）。

**lite 降级**：`liteFallback === true` 时重试上限置 0，直接失败。

### 6.7 模型清单与计费权重

`product.json` 共 36 个模型。关键几项：

| id | 上下文 | 输出 | 工具 | 图片 | 思考 | 计费 |
|---|---|---|---|---|---|---|
| `deepseek-v4-pro` | 1M | 128k | ✓ | ✓ | ✓ | x0.51 |
| `deepseek-v4-flash` | 1M | 50k | ✓ | ✓ | ✓ | x0.17 |
| `deepseek-v4.1-flash` | 1M | 128k | ✓ | ✓ | ✓ | x0.03 |
| `glm-5.3` | 1M | 64k | ✓ | ✓ | ✓ | x0.79 |
| `kimi-k3-2` | 1M | 32k | ✓ | ✓ | ✓ | x1.62 |
| `minimax-m3-pay` | 512k | 128k | ✓ | ✓ | ✓ | x0.25 |
| `default` | 200k | 24k | ✓ | ✗ | — | x2.00 |
| `auto` | 168k | 32k | ✓ | ✓ | ✓ | — |

模型关系：`defaultRelatedModels.lite = "deepseek-v4.1-flash"`，`builtin-lite = "wb-lite"`。

### 6.8 Agent 与工具

- `requestMaxStepLimit: 100000`、`requestSubAgentMaxStepLimit: 100000`（几乎无上限的 agent loop）
- `tools`: 47 个内置工具（Bash/Read/Write/Edit/Grep/Glob/Task/WebFetch 等）
- `agents`: 24 个内置 Agent，`builtInAgentsName` 4 个
- 模式（`X-Agent-Intent`）：`craft` / `ask` / `plan` / `debug`
- 推理档位：`minimal|low|medium|high|xhigh|max`
- 工具调用格式：**XML 标签**（非 JSON function call）

```xml
<attempt_completion>
<result>…最终结果…</result>
</attempt_completion>
```

> 规则（`TOOL_CALL_FORMAT_RULES`）：必须 XML、必须单选一个工具、禁止 ```json 包裹、禁止裸 `<result>`。

---

## 7. 遥测上报内容

### 7.1 标准事件 `/v2/report`

```json
[{ "code": "<eventCode>", "event": { "eventCode": "...", "timestamp": 0, "reportDelay": 0, ... } }]
```

注入字段（`apply*Fields` 系列）：`qimei`（QIMEI 设备 ID）、client IP、OS 信息、模型扩展信息、Host IDE、实验 key、产品信息、userinfo。

### 7.2 模型事件 `/llm/data/report`

字段表（从 exe 常量提取，含中文注释）：

```
conversation_id, conversation_request_id, prompt_request_id, trace_id,
message_id, model, agent_name, scene, request_type,
http_begin_status_code, http_end_status_code, model_error, model_error_code,
finish_flag, finish_reason, total_cost_ms, sse_connect_cost_ms, ttft_ms,
text_first_cost_ms, text_total_cost_ms, think_first_cost_ms, think_total_cost_ms,
total_bytes, total_chunks, completion_tokens, prompt_tokens, total_tokens,
text_content_bytes, text_content_chars, text_total_tokens,
think_content_bytes, think_content_chars, think_total_tokens,
recv_length, origin_length, report_version, report_source
```

> 这是**完整的模型性能埋点**：首字耗时、思考/正文分段耗时、chunk 数、token 用量、压缩前长度等。用于成本核算与 SLA 监控。

### 7.3 每次模型调用的日志埋点

`logModelCallCompletion` 记录：

```
step, attempt_no, result, started_at, time_to_first_token_ms,
input_tokens, output_tokens, total_tokens,
cached_read_tokens, cached_write_tokens, finish_reason,
error_category, error_subcategory, http_status_code,
node_error_code, retryable, error_code, error_type
```

---

## 8. 值得注意的设计点

1. **指纹是"随机 UUID + 闭源 SDK token"组合**，不是硬件派生。防多开靠 `machineId` 持久化 + TuringShield token 校验。
2. **企业账号不发送 device token**（`isEnterprise` 短路），说明企业流量走独立风控链路。
3. **自定义/第三方模型请求会主动剥离设备风险头和 Agent 归因头**，防止指纹泄漏给第三方端点。
4. **模型请求头数量极多**（约 20 个 `X-*`），且每个请求唯一值（`X-Request-ID`/`X-Conversation-Message-ID` 同为 UUID 去横线）。
5. **`X-Request-ID` 与 `X-Trace-ID` 互为 fallback**：注入时若已有 trace 则复用为 request id。
6. **重试有网关策略覆盖**：服务端可下发 `retry_policy` 强制/禁止重试，说明网关有动态限流控制权。
7. **无长连接心跳**，全部是 HTTP 轮询 + SSE；"在线状态"由消息中心轮询间接维持。
8. **遥测可被 `DISABLE_TELEMETRY` 关闭**，但 harness 的模型事件和 IDE 标准事件是两套独立开关（`telemetry.report.standard` / `telemetry.report.model`）。
9. **`X-Env-ID` 支持环境路由**（`production`/`staging`/`custom`），调试开关 `codingcopilot.envRouteMode`。
10. **代理支持**：`codingcopilot.httpProxySettings`（`none`/`system`/`manual`），harness 侧读 `http.proxy`/`http.proxySupport`/`http.noProxy`，**不支持 SOCKS**。

---

## 9. 证据索引

| 主题 | 文件 | 位置 |
|---|---|---|
| 产品配置（模型/端点/功能） | `extensions/genie/product.json` | 全文 |
| 鉴权拦截器 | `extensions/genie/out/extension/index.js` | 模块 694339 |
| UA 合并 | 同上 | 模块 14043035 |
| machineId 生成 | 同上 | 模块 `PluginClientInfoProvider` @13199763 |
| TuringShield | 同上 | 模块 28075 |
| backendIdentityHeaders | 同上 | 模块 186786 |
| 消息中心轮询 | 同上 | 模块 126510 + `MsgCenterCore` @11128300 |
| Token 刷新调度 | 同上 | `scheduleRefreshSession` @6659971 |
| 模型忙闲/额度 | 同上 | 模块 559017 |
| 遥测路径 | 同上 | 模块 817173 |
| LLMClient（裁剪/重试/SSE） | 同上 | 模块 5576 |
| 模型请求头出口 | `agent-harness.exe` | `axiosToFetchAdapter` @150168726 |
| 头常量表 | 同上 | 模块 63355 @158985966 |
| 重试体系 | 同上 | `ModelProviderImpl` @`CODEBUDDY_MODEL_401_MAX_RETRIES` 附近 |
| 模型事件字段 | 同上 | @150127027 |
| 协议文档 | `harness/.../docs/` | `ide-model-request-metadata.md`、`proxy.md`、`telemetry.md` |

---

## 10. 未覆盖项（诚实标注）

- **未运行抓包**：所有请求头/体均为静态代码推导，实际线上可能被网关追加/改写（如 `x-request-id`、`traceid` 响应头）。
- **TuringShield SDK 内部算法**：闭源原生模块，仅拿到调用契约（`initialize`/`fetchRiskDetect`），token 生成逻辑不可见。
- **`agent-harness.exe` 是 Bun 单文件**，部分字符串被压缩/内联，`cH`/`cl`/`ap`/`Kd` 等短变量未能全部还原数值（已在文中标注已知项）。
- **webview 侧逻辑**（`out/webviews/`）未展开，仅确认其为 Chat UI。
- **`/v2/config` vs `/v3/config` 的字段差异**未逐一比对。
