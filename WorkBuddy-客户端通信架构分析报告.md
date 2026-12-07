# WorkBuddy Desktop 5.12.3 — 客户端通信架构分析报告

> 分析对象：`F:\Program Files\WorkBuddy\`（WorkBuddy Desktop v5.12.3，腾讯 WorkBuddy）
> 分析方式：静态逆向（asar 解包 + 代码审计），未运行客户端、未发起任何网络请求
> 分析日期：2026-12-07
> 样本哈希基准：`versions/5.12.3/resources/app.asar`（183,682,347 bytes）

---

## 0. 结论摘要

| 维度 | 结论 |
|---|---|
| 技术栈 | Electron（`WorkBuddy-app.exe` 204MB）+ 内嵌 CLI 运行时（`@genie/workbuddy-desktop`，主进程 `main/index.js`） |
| 主 API 域名 | `https://www.workbuddy.cn`（生产）/ `https://staging.workbuddy.cn`（预发） |
| 模型网关 | `https://copilot.tencent.com/v2/chat/completions`，**非** OpenAI 官方域名，走腾讯自建网关 |
| 鉴权 | `Authorization: Bearer <accessToken>` + `X-User-Id` / `X-Enterprise-Id` / `X-Tenant-Id` / `X-Domain` |
| 刷新 | `POST /v2/plugin/auth/token/refresh`，`X-Refresh-Token` 头传 refresh_token |
| 指纹 | 双通道：**Qimei36**（腾讯设备指纹，原生 DLL）+ **TuringShield**（T-Sec 风控 token，原生 addon） |
| 会话传输 | ACP over Streamable HTTP：SSE 长连接 + POST + DELETE，`Acp-Connection-Id` 关联 |
| 心跳 | 应用层 60s 无数据判定超时，每 10s 巡检一次 |
| 重连 | 指数退避 1s → 30s 上限，±25% 抖动，默认无限重试 |
| 遥测 | 腾讯 Aegis / Galileo：`https://galileotelemetry.tencent.com/collect` |

---

## 1. 安装结构与代码分布

```
WorkBuddy/
├── WorkBuddy.exe                    545KB  启动器/修复器
├── RepairApp.exe / WorkBuddyUpdateService.exe  更新与修复
├── activation.record                安装激活记录（WB-ACTIVATION-1 / healthy / 5.12.3）
└── versions/5.12.3/
    ├── WorkBuddy-app.exe            204MB  Electron 主程序
    ├── resources/
    │   ├── app.asar                 183MB  业务代码（本次解包对象）
    │   ├── app.asar.unpacked/       原生模块 + 主进程代码
    │   ├── qimei.dll                Qimei 设备指纹 SDK
    │   ├── wb-guest-sdk/wb.js       外部页面桥接 SDK
    │   └── vendor/ / qm/ / scripts/
    └── locales/ chrome_*.pak icudtl.dat ...
```

解包结果：**12,930 个文件 / 764MB**。核心目录：

| 目录 | 作用 |
|---|---|
| `main/` | Electron 主进程（约 600+ 个 CJS 模块，压缩后单行） |
| `cli/dist/` | 内嵌 Agent CLI 运行时（`codebuddy-lite-wb.mjs` + 100+ 懒加载 chunk） |
| `renderer/` | 前端页面资源 |
| `node_modules/` | 依赖（undici / koffi / node-pty / qimei-node / wss 等） |
| `resources/` | 插件、扩展、模板、品牌资源 |

关键模块定位：

| 功能 | 文件 |
|---|---|
| 产品配置（域名/模型/指纹 key） | `cli/product.json` |
| 模型请求转发（VLM 代理） | `main/server.js` |
| 会话传输（ACP/SSE/心跳/重连） | `main/account.js` |
| Qimei 指纹检测 | `main/gpu-device-header.js` + `main/qimei-helper.js` |
| Turing 风控 token | `main/turing-sdk.js` |
| 设备 token 头注入 | `main/device-token.js` |
| 登录态请求头提供者 | `main/module.app-server.js` |
| 凭证池预热 | `main/cli-prewarm-pool.js` |
| 遥测 Aegis | `renderer/assets/aegis-bootstrap-*.js` |

---

## 2. 环境与域名矩阵

`cli/product.json` 定义了完整域名拓扑：

```json
{
  "endpoint": "https://www.workbuddy.cn",
  "stagingEndpoint": "https://staging.workbuddy.cn",
  "officialEndpoints": [
    "https://www.workbuddy.cn",
    "https://staging.workbuddy.cn",
    "https://wb.tencentbuddy.com",
    "https://copilot.tencent.com",
    "https://staging-copilot.tencent.com",
    "https://www.codebuddy.ai",
    "https://staging-codebuddy.tencent.com"
  ],
  "authentication": {
    "id": "workbuddy-desktop",
    "type": "account-scoped-external-link",
    "label": "TencentCloud",
    "attributes": {
      "usernameHeader": "X-User-Id",
      "usernameEncode": "URLEncode",
      "tokenHeader": "Authorization",
      "tokenType": "bearerToken",
      "prefixPath": "/plugin",
      "platform": "workbuddy"
    }
  }
}
```

配套域名白名单：

- **internalDomain**：`copilot.tencent.com`、`staging-copilot.tencent.com`、`www.codebuddy.cn`、`staging.codebuddy.cn`、`www.workbuddy.cn`、`staging.workbuddy.cn`
- **iOADomain**：`tencent.sso.copilot.tencent.com`、`tencent.sso.codebuddy.cn` 等（企业 SSO）
- **cloudHostedDomain**：`*.sso.copilot.tencent.com`、`*.copilot.qq.com` 等（通配，云托管会话）

其他功能性域名：

| 域名 | 用途 |
|---|---|
| `https://galileotelemetry.tencent.com` | 遥测（Aegis 上报、OTLP traces/logs/metrics） |
| `https://api.account.tencent.com` / `oauth2.account.tencent.com` | 腾讯统一账号 OAuth |
| `https://open.workbuddy.cn` | 开放平台授权 |
| `https://static.workbuddy.cn` | 静态资源（skills 包、浏览器扩展版本） |
| `https://space-cdn.workbuddy.cn` | 空间 CDN |
| `https://client-pkg-1258344699.cos.accelerate.myqcloud.com` | 威胁情报库下载（`workbuddy_channel.db`） |
| `https://download.codebuddy.cn` | 分享缩略图、模型图标 |

> 预发环境由 `staging.workbuddy.cn` / `staging-copilot.tencent.com` 成套切换，非单点开关。

---

## 3. 接口清单

### 3.1 模型推理（核心）

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/v2/chat/completions` | **主推理接口**，OpenAI Chat Completions 兼容格式，SSE 流式 |
| POST | `/api/v1/acp` | ACP 会话主通道（JSON-RPC over Streamable HTTP） |
| POST | `/api/v1/acp/bootstrap` | 首次/重连引导，替代 GET |
| DELETE | `/api/v1/acp` | 主动关闭会话（超时 5s） |
| POST | `/api/v1/acp`（本地） | 本地模型：`http://127.0.0.1:52741/v1/chat/completions` |
| POST | `/skills/vlm/chat`（本地回环） | 技能侧 VLM 代理入口 |

URL 归一化逻辑（`main/server.js`）：

```js
var vU = `/v2/chat/completions`;
var yU = `https://copilot.tencent.com/v2/chat/completions`;

function buildVlmUpstreamUrl(e) {
  let t = new URL(e), n = t.pathname.replace(/\/+$/, ``);
  return t.pathname = n.endsWith(vU) ? n
       : n.endsWith(`/v2`) ? `${n}/chat/completions`
       : `${n}${vU}`, t.toString();
}
```

即：自定义网关地址若以 `/v2` 结尾，会自动补 `/chat/completions`；否则直接拼 `/v2/chat/completions`。

### 3.2 鉴权与账号

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/v2/plugin/auth/token/refresh` | 刷新 access_token（`X-Refresh-Token` 头） |
| POST | `/v2/plugin/auth/logout` | 登出（带 `X-No-Authorization` 等抑制头） |
| GET | `/v2/plugin/auth/state?platform=...` | 登录态探测 |
| GET | `/v2/plugin/auth/accounts` | 账号列表 |
| POST | `/v2/plugin/account/switch` | 切换账号 |
| POST | `/v2/plugin/device/auth/code` | 设备码登录 |
| GET | `/signin/switch/login?platform=app` | OAuth 登录起点 |
| GET | `/signin/oneid/exchange` | OneID code 换 ticket |
| GET | `/signin/finalize` | 换 access_token / refresh_token |
| GET | `/signin/oneid/exchange?type=wecom` | 企微扫码登录 |
| POST | `/auth-v2/realms/copilot/signin/switch/state_token` | 切换账号 state token |
| POST | `/v2/account/switch` | 账号切换（CLI 侧） |
| GET | `/v1/auth/state/introspect` | 登录态自省 |
| POST | `/v1/auth/handshake/accept` / `reject` | 握手确认/拒绝 |
| POST | `/v1/auth/select_account` / `/v1/auth/new/select_account` | 多账号选择 |
| POST | `/v1/auth/sms/code/init` / `send` / `verify` | 短信验证码 |
| POST | `/v1/auth/safe_verify/result` | 安全验证结果回传 |
| GET | `/v1/authn/encrypt_setting` | 加密策略下发 |
| POST | `/v1/authn/sso` | SSO 登录 |
| GET | `/oneid/authz/wb/wecom/token/refresh` | 企微 token 刷新 |

### 3.3 额度 / 计费

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/v2/billing/meter/get-enterprise-user-usage` | 企业用户用量 |
| GET | `/v2/billing/meter/daily-checkin` | 每日签到 |
| GET | `/v2/billing/meter/checkin-activity-status` | 签到活动状态 |
| GET | `/v2/user/cloudagent/quota` | 云 Agent 配额 |
| GET | `/v2/user/cloudagent/entitlement` | 权益 |
| POST | `/api/v1/open-platform/charge-user/entitlement/check` | 权益校验 |

### 3.4 会话 / 对话

| 方法 | 路径 |
|---|---|
| GET/POST | `/v2/as/conversations`、`/v2/as/conversations/{id}` |
| GET | `/console/as/conversations`、`/console/as/conversations/batch-get` |
| GET | `/api/v1/sessions`、`/api/v1/sessions/live`、`/api/v1/sessions/pins`、`/api/v1/sessions/workspaces` |
| GET | `/api/v1/stats/session` |
| GET/POST | `/im/api/buddy/tasks`、`/im/api/buddy/c2c/tasks`、`/im/api/buddy/session/acp-credential` |

### 3.5 模型与配置

| 方法 | 路径 |
|---|---|
| GET/POST | `/v1/model-variants`、`/api/v1/model-variants/lite`、`/api/v1/model-variants/lite/reset` |
| GET | `/v2/enterprises/personal/models` |
| POST | `/v2/as/moderation/text`（内容审核） |
| GET | `/v2/feature-flag/api` |
| GET | `/v3/config`、`/v3/info` |
| GET | `/v2/update`、`/v2/download/{...}`（升级） |

### 3.6 连接器 / 扩展 / 市场

| 方法 | 路径 |
|---|---|
| GET/POST | `/console/as/connector/registry2c/list`、`/console/as/connector/user/` |
| POST | `/console/as/connector/oauth/{name}/start` / `connect` / `revoke` |
| GET | `/console/as/connector/oauth/{name}/status`、`/accesstoken` |
| POST | `/console/as/connector/oauth/auth-status`（批量，50/批） |
| GET/POST | `/v2/operation-platform/market/connectors`（list/search/user-records） |
| POST | `/v2/operation-platform/appearance/resources`（主题/配色） |
| GET | `/portal/user-asset/appearance/get` |

### 3.7 遥测 / 日志

| 方法 | 路径 |
|---|---|
| POST | `https://galileotelemetry.tencent.com/collect`（Aegis） |
| POST | `https://galileotelemetry.tencent.com/v1/traces` |
| POST | `https://galileotelemetry.tencent.com/v1/logs` |
| POST | `https://galileotelemetry.tencent.com/v1/metrics` |

---

## 4. 请求头构造（重点）

### 4.1 模型网关请求头（`buildVlmGatewayHeaders`）

`main/server.js` 中实装：

```js
function buildVlmGatewayHeaders(e) {
  let t = {}, n = e.appVersion?.trim() || `0.0.0`, r = e.cliVersion?.trim();
  e.userId?.trim() && (t[`X-User-Id`] = e.userId.trim()),
  e.enterpriseId?.trim() && (t[`X-Enterprise-Id`] = e.enterpriseId.trim(),
                             t[`X-Tenant-Id`] = e.enterpriseId.trim()),
  e.domain?.trim() && (t[`X-Domain`] = e.domain.trim()),
  t[`X-Product`] = e.deploymentType?.trim() || `SaaS`,
  t[`X-IDE-Type`] = `WorkBuddy`,
  t[`X-IDE-Name`] = `WorkBuddy`,
  t[`X-IDE-Version`] = n,
  t[`X-Private-Data`] = `true`,
  t[`User-Agent`] = [`WorkBuddy/${n}`, `WorkBuddy/${n}`, ...r ? [`CLI/${r}`] : []].join(` `);
  return t;
}
```

**UA 形态**：`WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/<cliVersion>`（WorkBuddy 段重复两次，不是笔误，是刻意构造的指纹特征）。

### 4.2 网关附加头（`applyGatewayHeaders`）

```js
function applyGatewayHeaders(e, t, n) {
  e.set(`Accept`, `application/json`);
  e.set(`Content-Type`, `application/json`);
  e.set(`x-requested-with`, `XMLHttpRequest`);
  e.set(`X-Conversation-ID`, t);
  e.set(`X-Conversation-Request-ID`, n.conversationRequestId);
  e.set(`acp-connection-id`, n.acpConnectionId);
  e.set(`X-Conversation-Message-ID`, randomUUID());
  e.set(`X-Request-ID`, randomUUID());
  e.set(`X-Agent-Intent`, `craft`);
  e.set(`X-Agent-Purpose`, `conversation`);
  e.set(`x-codebuddy-request`, `1`);
  for (let [k, v] of CU) e.set(k, e.get(k) || v);
  applyTraceHeaders(e);
}
var CU = [[`X-IDE-Type`,`WorkBuddy`],[`X-IDE-Name`,`WorkBuddy`],
          [`X-IDE-Version`,`0.0.0`],[`X-Private-Data`,`true`],[`X-Product`,`SaaS`]];
```

### 4.3 链路追踪头（`applyTraceHeaders`）

```js
function applyTraceHeaders(e) {
  let t = randomBytes(16).toString(`hex`),   // traceId 32 hex
      n = randomBytes(8).toString(`hex`),    // spanId 16 hex
      r = randomBytes(8).toString(`hex`);    // parentSpanId
  e.set(`traceparent`, `00-${t}-${n}-01`);
  e.set(`b3`, `${t}-${n}-1-${r}`);
  e.set(`X-B3-TraceId`, t);
  e.set(`X-B3-ParentSpanId`, r);
  e.set(`X-B3-SpanId`, n);
  e.set(`X-B3-Sampled`, `1`);
  e.set(`X-Trace-ID`, t);
}
```

W3C Trace Context + Zipkin B3 双格式并行，采样率恒为 1（100%）。

### 4.4 透传过滤

转发上游前会剔除以下头（`main/server.js`）：

```js
var bU = [`connection`,`keep-alive`,`te`,`trailer`,`trailers`,`transfer-encoding`,`upgrade`];
var xU = new Set([...bU, `proxy-authorization`,`proxy-connection`,`host`,
                  `content-length`,`expect`,`accept-encoding`,`authorization`,
                  `x-workbuddy-mcp-context`,`origin`]);
```

即：**客户端自带的 Authorization 会被丢弃**，由代理层用 session token 重新注入。

### 4.5 业务接口请求头（CLI 侧 `buildHeaders`）

```js
{
  Accept: `application/json`,
  Authorization: `Bearer ${auth.accessToken}`,
  "Content-Type": `application/json`,
  "X-User-Id": account.uid ?? ``,
  "X-Enterprise-Id": account.enterpriseId,   // 有企业时
  "X-Tenant-Id": account.enterpriseId,       // 同上
  "X-Domain": auth.domain,                   // 有域时
}
```

### 4.6 完整请求头速查表

| 头名 | 来源 | 示例 |
|---|---|---|
| `Authorization` | session.accessToken | `Bearer eyJhbGci...` |
| `X-User-Id` | account.uid | `1234567890` |
| `X-Enterprise-Id` / `X-Tenant-Id` | account.enterpriseId | `ent_xxx`（个人账号为空） |
| `X-Domain` | auth.domain / endpoint authority | `www.workbuddy.cn` |
| `X-Product` | deploymentType | `SaaS` |
| `X-IDE-Type` / `X-IDE-Name` | 常量 | `WorkBuddy` |
| `X-IDE-Version` | appVersion | `5.12.3` |
| `X-Private-Data` | 常量 | `true` |
| `X-Client-Platform` | process.platform 映射 | `win` / `mac` / `linux` |
| `X-Client-Version` | appVersion | `5.12.3` |
| `X-WB-UA` | 构造串 | `run-environment=local-environment&caller=main&version=5.12.3` |
| `X-Language` | app-config.json locale | `zh-CN` |
| `X-Conversation-ID` | 会话 ID | UUID |
| `X-Conversation-Request-ID` | 请求级 UUID | UUID |
| `X-Conversation-Message-ID` | 消息级 UUID | UUID |
| `X-Request-ID` / `X-Trace-ID` | 随机 | 32 hex |
| `traceparent` | W3C | `00-<32hex>-<16hex>-01` |
| `b3` | Zipkin | `<trace>-<span>-1-<parent>` |
| `X-B3-TraceId` / `X-B3-SpanId` / `X-B3-ParentSpanId` / `X-B3-Sampled` | 同上 | — |
| `X-Agent-Intent` | 常量 | `craft` |
| `X-Agent-Purpose` | 常量 | `conversation` |
| `X-Agent-Runtime` | 枚举 | `local-agent` / `cloud-agent` / `agent-agent` |
| `x-codebuddy-request` | 常量 | `1` |
| `x-requested-with` | 常量 | `XMLHttpRequest` |
| `Acp-Connection-Id` | SSE 连接 ID | 服务端下发 |
| `X-Device-Token` | TuringShield | 风控 token |
| `X-Device-Id-List` | Qimei36 | `{"qimei36":"..."}` |
| `X-Custom-Channel-Id` | 常量 | `unknown` |
| `X-Model-ID` | 模型 ID | `deepseek-v4.1-flash` |
| `X-Service-Id` | 服务代理 | 服务名 |

### 4.7 `X-WB-UA` 构造细节

```js
function desktopClientPlatform() {
  return process.platform === `darwin` ? `mac`
       : process.platform === `win32`  ? `win`
       : `linux`;
}
function withClientVersion(e, t) {
  let n = t?.trim();
  return n && ir.test(n) ? `${e}&version=${n}` : e;   // ir = /^[0-9A-Za-z][0-9A-Za-z._+-]{0,63}$/
}
function catalogRequestHeaders(e) {
  let t = e ?? { runEnvironment: `local-environment`, caller: `main` };
  return {
    "X-Platform": `desktop`,
    "X-Client-Platform": desktopClientPlatform(),
    "X-WB-UA": withClientVersion(`run-environment=${t.runEnvironment}&caller=${t.caller}`, desktopAppVersion()),
  };
}
```

`run-environment` 取值：
- `local-environment` — 本机运行
- `cloud-environment` — 云端计算机 / 云沙箱（`caller=cloud-computer` 或 `caller=main`）

---

## 5. 指纹体系（重点）

WorkBuddy 采用**双指纹 + 一风控**三层结构：

```
设备侧采集
├── Qimei36   （腾讯设备唯一标识，原生 SDK，持久化 7 天）
├── TuringShield（T-Sec 风控 token，后台 5min 刷新）
└── YYB ClickId  （应用宝渠道归因，仅安装来源）
        │
        ▼
  X-Device-Id-List: {"qimei36":"..."}   /   X-Device-Token: <turing>
        │
        ▼
  所有鉴权类请求（/v1/auth/*, /signin/*, /v2/plugin/auth/*）
```

### 5.1 Qimei36

**App Key（`cli/product.json`）**：

```json
"qimei36AppKey": {
  "darwin": "0MAC070JLSCWV1CM",
  "win32":  "0WIN070JLSH64IEE"
}
```

**生成方式**：调用腾讯 `@tencent/qimei-node` 原生 SDK（`resources/qimei.dll`），通过**独立子进程**执行（`main/qimei-helper.js`），避免阻塞主进程：

```js
function loadQimeiSdk() {
  let e = process.platform === `win32`
    ? require("@tencent/qimei-node/src/win/index")
    : require("@tencent/qimei-node/src/mac/index");
  return e.default ?? e;
}
async function main() {
  let e = process.env.WORKBUDDY_QIMEI_APP_KEY?.trim() ?? ``;
  let t = await new (loadQimeiSdk())({
    appKey: e,
    dllPath: process.env.WORKBUDDY_QIMEI_DLL_PATH?.trim() ?? ``,
  }).getQimei36();
  await writeResult(isValidQimei36(t) ? { ok: true, qimei36: t } : { ok: false, error: `qimei36 empty` });
}
```

**缓存策略（`main/gpu-device-header.js`）**：

| 参数 | 值 | 含义 |
|---|---|---|
| 缓存文件 | `~/.workbuddy/qimei-cache.json`（或 `WORKBUDDY_CONFIG_DIR`） | 持久化位置 |
| `g` | `6048e5` = 7 天 | 缓存新鲜度阈值 |
| `d` | `6e4` = 60s | 子进程超时 |
| `f` | `5e3` = 5s | `getAsync` 竞争超时 |
| `_` | `3e3` = 3s | 刷新前延迟 |

```js
function isCacheFresh(e, t) {
  return e !== undefined && e <= t && t - e < g;   // g = 7 天
}
```

缓存结构：`{"qimei36":"...","detectedAt":<ms>}`。写入走 `tmp + rename` 原子替换。

**注入头**（`main/module.app-server.js`）：

```js
var ve = `X-Device-Token`,
    ye = `X-Custom-Channel-Id`,
    be = `X-Device-Id-List`,
    xe = `unknown`;

// 组装
return i || o
  ? e[be] = JSON.stringify({
      ...i ? { qimei36: i } : {},
      ...o ? { clickId: o, mediaCode: `yyb` } : {}
    })
  : this.logger.warn(`[auth/state] qimei36 unavailable, X-Device-Id-List omitted ... 
      incentive-ad features (e.g. 腾讯会议免费加时) may fail to attribute this device.`);
```

**用途**：新用户/激励归因（例如腾讯会议免费加时）。缺失不阻断登录，只影响激励类功能。

### 5.2 TuringShield（设备风控）

**配置（`cli/product.json`）**：`"turingSdk": { "channelId": 109144 }`

**实现（`main/turing-sdk.js`）**：加载原生 addon `native/turing-sdk/build/Release/TuringShieldSDK.dll`。

```js
var DEFAULT_REQUEST_TIMEOUT_MS     = 15e3;    // 15s
var DEFAULT_REFRESH_INTERVAL_MS   = 3e5;     // 5min
var DEFAULT_RETRY_BASE_DELAY_MS   = 3e4;     // 30s
var DEFAULT_RETRY_MAX_DELAY_MS    = 3e5;     // 5min
var MAX_DURATION_MS               = 864e5;   // 24h
```

初始化：

```js
this.platform === `darwin`
  ? e.binding.configure(channelId, productName, productVersion, keychainStorageEnabled ?? false)
  : e.binding.configure(channelId, productName, productVersion);
```

取 token：

```js
fetchDeviceToken({
  usingCachedMessage: e.usingCachedMessage ?? true,
  includesOutdatedMessage: e.includesOutdatedMessage ?? true,
  includesDeviceInfo: true,
  timeoutMs: 15e3,
});
```

**刷新策略**：

| 项 | 值 |
|---|---|
| 后台刷新间隔 | 5 分钟 |
| 触发时机 | 启动（`startup`）、系统唤醒（`resume`）、软过期（`soft-expired`） |
| 失败退避 | `base * 2^(n-1)`，上限 5 分钟，最多 20 次指数 |
| 并发控制 | `refreshInFlight` 单飞，`generation` 防乱序覆盖 |
| 开关 | `WORKBUDDY_TURING_ENABLED` 环境变量 / 远程 feature flag |

**注入头**（`main/device-token.js`）：

```js
var t = `X-Device-Token`, n = `X-Device-Token-Error`, r = `device-token`;

async function lookupDeviceRisk(e) {
  try { return await raceLookupTimeout(e.getResult()); } catch (e) {
    if (e instanceof DeviceTokenLookupTimeoutError && Date.now() - o >= a)   // a = 60s 限频告警
      console.warn(`[DeviceToken] lookup timed out; sending request without device token`);
    throw e;
  }
}
```

- 单次查询超时 **3s**（`i = 3e3`），超时后请求**不带 token 继续**（fail-open）。
- 失败时回填 `X-Device-Token-Error` 说明原因。

**作用域**：`setDeviceTokenSource` 绑定了 `origins()`，只在官方域名（endpoint + trustedOrigins）注入，不污染第三方请求。

### 5.3 其余设备信息

| 项 | 实现 |
|---|---|
| GPU 设备名 | `WORKBUDDY_GPU_DEVICE_NAME`，从 `app.getGPUInfo` 的 `glRenderer` 解析（`ANGLE Metal Renderer` / `ANGLE (...)`） |
| 客户端平台 | `process.platform` → `mac` / `win` / `linux` |
| 语言 | `app-config.json` 的 `locale`，默认 `zh-CN` |
| 安装指纹 | `installationFingerprint` = `version + localVersion + installPath + version + resolvedVersion + installedAt + last*` |
| 设备唯一 ID（本地） | 未见独立 `device_id` 文件；设备身份主要由 Qimei36 承担 |

---

## 6. 会话传输协议（ACP）

### 6.1 结构

```
Client                                Gateway
  │  POST /api/v1/acp/bootstrap  ────────►│   首次或重连
  │  ◄──── 200 + Acp-Connection-Id ───────│
  │  GET  /api/v1/acp            ────────►│   建立 SSE 长连接
  │  ◄──── text/event-stream ─────────────│   JSON-RPC 消息
  │  POST /api/v1/acp            ────────►│   客户端上行消息
  │  DELETE /api/v1/acp          ────────►│   主动关闭（5s 超时）
```

关键点：`Acp-Connection-Id` 由**服务端**在响应头下发，客户端必须携带，否则报错：

```js
let y = _.headers.get(`Acp-Connection-Id`);
if (!y) throw Error(`Server did not return Acp-Connection-Id header`);
```

### 6.2 SSE 事件格式

标准 SSE，`event: message` 才解析，数据为 JSON-RPC：

```js
if (t.type !== `message`) continue;
let e = JSON.parse(t.data);
if (e && typeof e === `object` && `jsonrpc` in e) {
  ee && t.id !== undefined && ee.has(t.id) ? (ee.delete(t.id), S?.(e)) : enqueueMessage(e);
}
```

支持 `Last-Event-ID` 断点续传：

```js
ce && (e[`Last-Event-ID`] = ce);
```

### 6.3 背压控制

```js
{ highWaterMark: 100, lowWaterMark: 50, pauseTimeout: 5e3 }
```

- 队列 ≥100 条暂停读取
- ≤50 条恢复
- 暂停超时 5s 强制恢复（防死锁）

---

## 7. 心跳与时间间隔（重点）

### 7.1 SSE 应用层心跳

```js
{ heartbeatTimeout: d = 6e4, connectionTimeout: f = 3e4, postTimeout: p = 3e4 }
```

```js
function startHeartbeatCheck(e) {
  d <= 0 || (Ce = setInterval(() => {
    Date.now() - Se > d && (console.warn(`[StreamableHTTP] Heartbeat timeout, triggering reconnect`), e());
  }, 1e4));    // 每 10s 检查一次
}
```

| 参数 | 值 | 说明 |
|---|---|---|
| 心跳超时阈值 | **60s** | 60s 内无任何 SSE 数据即判定超时 |
| 巡检粒度 | **10s** | 每 10s 检查一次 `lastActivity` |
| 连接建立超时 | **30s** | 首包超时 |
| POST 超时 | **30s** | 上行消息 |
| DELETE 超时 | **5s** | 主动断开 |

> 注意：心跳不是“定时发 ping”，而是**被动判定**——任何 SSE 数据（含注释行 `:`）都会刷新 `lastActivity`。服务端靠定期发注释保活。

### 7.2 重连退避

```js
function calculateDelay(e) {
  let t = Math.min(ne * 2 ** (e - 1), re);      // ne = 1e3, re = 3e4
  if (!ie) return t;
  let n = 0.25 * (Math.random() * 2 - 1);       // ±25% 抖动
  return Math.round(t * (1 + n));
}
```

| 参数 | 值 |
|---|---|
| 初始延迟 | **1s** |
| 最大延迟 | **30s** |
| 最大重试 | `Infinity`（默认无限） |
| 抖动 | ±25% |
| 序列 | 1s → 2s → 4s → 8s → 16s → 30s → 30s … |

重连时优先走 `POST /api/v1/acp/bootstrap` 而非裸 GET：

```js
let e = x && n === 1 && !O;             // 首次带 bootstrapBody
let i = !e && n > 1 && !O ? te?.() : undefined;   // 重连带 reconnectBootstrap
```

### 7.3 其他周期任务

| 任务 | 间隔 | 来源 |
|---|---|---|
| Turing 设备 token 后台刷新 | **5 min** | `main/turing-sdk.js` |
| Turing 失败重试 | 30s → 5min 指数 | 同上 |
| Qimei 缓存有效期 | **7 天** | `main/gpu-device-header.js` |
| Qimei 首次探测延迟 | 3s | 同上 |
| 企业自定义模型策略刷新 | **5 min**（`kl = 3e5`） | `main/connector-harness-marketplace.js` |
| 企业策略 fail-open 重试 | 较短间隔 | 同上 |
| 扩展目录（ExtensionCatalog）刷新 | **15 min**（`9e5`） | `main/daemon-bootstrap.js` |
| CLI 预热池空闲 TTL | **15 min**（`D = 9e5`） | `main/cli-prewarm-pool.js` |
| CLI 预热池健康探测 | 启动后 10s，之后 20s 周期（`x=1e4`、`w=2e4`） | 同上 |
| CLI 预热池健康探测超时 | 2s（`E = 2e3`） | 同上 |
| CLI 预热池异常退出退避 | 10s（`S = 1e4`） | 同上 |
| CLI 预热池最大池大小 | 20（`O = 20`） | 同上 |
| Computer Use 窗口轮询 | **800ms**（`POLL_INTERVAL_MS$3`） | `main/main-bootstrap.js` |
| Computer Use 连接超时 | 1.5s | 同上 |
| Computer Use 请求超时 | 5s | 同上 |
| Computer Use 图标重试 | 60s | 同上 |
| 孤儿 helper 回收 TTL | 30 min（`18e5`） | 同上 |
| 麦克风权限轮询 | 4s | `main/main-bootstrap.js` |
| 任务空闲堆修剪延迟 | 3s，轮询 400ms | 同上 |
| 空闲堆修剪冷却 | 30s | 同上 |
| Aegis 进程性能上报 | `processPerformanceIntervalMin`（分钟） | `renderer/assets/aegis-bootstrap` |
| Aegis 网络上报 | `networkIntervalMin`（分钟） | 同上 |
| CLI 日志清理 | 30 min（`18e5`） | `cli/dist/codebuddy-lite-wb.mjs` |
| CLI 深度清理 | 2h（`72e5`） | 同上 |
| CLI 历史清理 | 1h（`36e5`） | 同上 |
| CLI 事件清理 | 15 min（`9e5`） | 同上 |

### 7.4 IM 通道心跳（QQ / Discord / 钉钉）

| 平台 | 机制 |
|---|---|
| Discord | `heartbeat_acked` 标记；未 ACK 则 `close(4000)` 重连 |
| QQ Bot | 同上，`close(4000, 'Heartbeat timeout')` |
| 钉钉 | 自定义 `stopHeartbeat()`，未 ACK 触发重连 |

这三者是标准 WebSocket 网关心跳，间隔由各自协议下发（Discord 在 `HELLO` opcode 中给 `heartbeat_interval`），代码侧未硬编码。

---

## 8. 模型请求链路（重点）

### 8.1 完整链路

```
Renderer / Agent
      │  (OpenAI SDK 兼容调用)
      ▼
本地 VLM 代理  127.0.0.1:<随机端口>/skills/vlm/chat
      │  校验 Bearer token + x-workbuddy-mcp-context 信封
      ▼
VlmUpstream.forward()
      │  补全头 + 重新注入 Authorization
      ▼
https://copilot.tencent.com/v2/chat/completions
```

### 8.2 本地代理准入（`VlmProxy.dispatch`）

```js
async dispatch(e, t) {
  let n = this.admit(e, t);                    // 1. 准入
  if (!n) return;
  let r = await this.readBody(e, t);           // 2. 读 body（上限 32MB）
  if (r !== undefined) {
    if (!this.options.getAccessToken()?.trim()) { writeJson(t, 401, { error: `not_logged_in` }); return; }
    if (!await this.options.authorizeRequest(n)) { writeJson(t, 403, { error: `user_denied` }); return; }
    if (this.sessions.resolve(readBearerToken(e), readHeader(e, `x-workbuddy-mcp-context`)) !== n) {
      writeJson(t, 401, { error: `unauthorized` }); return;
    }
    await this.relay(e, t, r, n);
  }
}
```

准入规则：

```js
admit(e, t) {
  if (!isLoopbackAuthority(readHeader(e, `host`), this.port)) → 403 forbidden   // 必须 127.0.0.1
  if (e.headers.origin !== undefined)                          → 403 forbidden   // 禁止浏览器来源
  if (pathname !== this.options.chatPath)                      → 404 not_found
  if (e.method !== `POST`)                                     → 405
  ...
}
```

**防跨站**：任何带 `Origin` 头的请求直接拒绝，只允许无 Origin 的本地进程调用。

### 8.3 会话 token 机制（`VlmSessionLedger`）

```js
acquire(sessionId, url) {
  let r = this.bySession.get(sessionId);
  if (!r) {
    let token = randomBytes(32).toString(`base64url`);   // 43 字符
    r = {
      token,
      metadata: { acpConnectionId: uuid(), conversationRequestId: uuid() },
    };
    this.bySession.set(sessionId, r);
    this.sessionByToken.set(token, sessionId);
  }
  return { url, token: r.token, context: this.envelope.sign({ sessionId }) };
}
```

**上下文信封**（HMAC-SHA256 签名，32 字节随机密钥）：

```js
class VlmContextEnvelope {
  constructor(e = {}) {
    this.secret = Buffer.from(e.secret ?? randomBytes(32));
    if (this.secret.length < 32) throw Error(`[Vlm] 上下文签名密钥至少 32 字节`);
  }
  sign(e) {
    let n = Buffer.from(JSON.stringify({ sessionId: e.sessionId.trim() }), `utf8`).toString(`base64url`);
    return `${n}.${this.digest(n).toString(`base64url`)}`;
  }
  digest(e) { return createHmac(`sha256`, this.secret).update(e).digest(); }
}
```

- 信封 = `base64url(payload) + "." + base64url(HMAC)`，形同精简 JWT
- 通过 `x-workbuddy-mcp-context` 头传递
- 验证用 `timingSafeEqual` 防时序攻击
- 密钥**进程内随机生成**，不落盘，重启即失效

### 8.4 上游转发（`VlmUpstream.send`）

```js
send(e, t) {
  let n = new Headers;
  for (let [k, v] of Object.entries(e.req.headers))
    v === undefined || xU.has(k) || n.set(k, ...);
  for (let [k, v] of Object.entries(this.deps.getRequestHeaders?.() ?? {}))
    v !== undefined && v.trim() && n.set(k, v);
  applyGatewayHeaders(n, e.sessionId, e.metadata);
  n.set(`Accept-Encoding`, `identity`);
  n.set(`Authorization`, `Bearer ${t}`);
  return this.fetchImpl(this.resolveUpstreamUrl(), {
    method: `POST`, redirect: `manual`, headers: n,
    body: new Uint8Array(e.body), signal: e.signal,
  });
}
```

- `Accept-Encoding: identity`：禁用压缩，保证流式实时性
- `redirect: manual`：不跟随重定向（防劫持）

### 8.5 401 自动刷新重放

```js
async forward(e) {
  let t = requireAccessToken(this.deps), n = await this.send(e, t);
  return n.status !== 401 || !this.deps.refreshSession ? n : this.retryAfterRefresh(e, n);
}
async retryAfterRefresh(e, t) {
  let n = Buffer.from(await t.arrayBuffer());       // 缓存响应体
  let replayFirst = () => new Response(new Uint8Array(n), { status: t.status, headers: t.headers });
  try { await this.deps.refreshSession(); }
  catch (e) { ...; return replayFirst(); }          // 刷新失败 → 返回原 401
  let r = this.deps.getAccessToken()?.trim();
  return r ? this.send(e, r) : replayFirst();
}
```

**请求体只发一次**，401 时用缓存响应回放，不重放请求体——这是为了 SSE 流不可重放做的设计。

### 8.6 超时与限额

| 参数 | 值 |
|---|---|
| 上游超时 | **570,000ms = 9.5 分钟**（`57e4`） |
| 请求体上限 | **33,554,432 = 32MB** |
| 客户端断开 | `res.once('close')` → abort |

9.5 分钟这个值明显是按长推理模型（reasoning）拉满输出的场景定的。

### 8.7 模型清单

模型目录**硬编码在 `cli/product.json`**，不实时拉取。节选：

| 模型 ID | Credits | 上下文 | 输出 | 多模态 | 推理 |
|---|---|---|---|---|---|
| `default` | x2.00 | 200K | 24K | ✗ | — |
| `deepseek-v4-pro` | x0.51 | 1M | 128K | ✓ | ✓ |
| `deepseek-v4-flash` | x0.17 | 1M | 50K | ✓ | ✓ |
| `deepseek-v4.1-flash` | x0.03 | 1M | 128K | ✓ | ✓ |
| `deepseek-v3-2-volc` | — | 96K | 32K | ✓ | ✓ |
| `minimax-m2.5` / `m2.7` | — | 200K | 48K | ✓ | ✓ |
| `minimax-m3-pay` | x0.25 | 512K | 128K | ✓ | ✓ |
| `glm-5.3` | x0.79 | 1M | 64K | ✓ | ✓ |
| `glm-5.3-flash` | x0.06 | 1M | 128K | ✓ | ✓ |
| `glm-5.3-flashx` | x0.14 | 1M | 128K | ✓ | ✓ |

推理参数统一形态：

```json
"reasoning": { "effort": "high" | "medium", "summary": "auto" }
```

或带档位：

```json
"reasoning": {
  "defaultEffort": "high",
  "supportedEfforts": ["low", "high", "max"],
  "canDisableThinking": true,
  "summary": "auto"
}
```

`relatedModels` 定义了降级映射：`lite` / `reasoning` 各自指向兜底模型。

### 8.8 OpenAI 兼容层

CLI 侧内置官方 OpenAI SDK（`lazy-lite-wb/5036.*.mjs`、`9781.*.mjs`）：

```js
create(e, t) {
  return this._client.post("/chat/completions",
    completions_resolveResourceRequestOptions(t, t => ({
      body: e, ...t, stream: e.stream ?? false, __security: { bearerAuth: true },
    }))
  )._thenUnwrap(t => e.stream ? normalizeChatCompletionStream(t) : t);
}
```

默认 `baseURL` 为 `https://api.openai.com/v1`（SDK 原生默认），但实际由 `baseURL: S.endpoint` 覆盖为 WorkBuddy 网关。

---

## 9. 鉴权与登录态

### 9.1 Token 模型

```js
{
  accessToken:   string,   // Bearer
  refreshToken:  string,
  expiresIn:     number,   // 秒
  refreshExpiresIn: number,
  expiresAt:     number,   // = now + expiresIn * 1000
  refreshExpiresAt: number,
  tokenType:     `Bearer`,
  domain:        string,   // 腾讯系多域
  enterpriseId:  string,
}
```

### 9.2 刷新

```js
await this.restOperations.post(`/v2${this.prefixPath}/auth/token/refresh`, {}, {
  headers: {
    ...this.enterpriseHeaders(t.auth),          // { "X-Domain": domain }
    "X-Refresh-Token": t.auth.refreshToken,
    "X-Auth-Refresh-Source": "plugin",
    ...i.traceSpan.requestHeaders,
  },
});
```

注意：**refresh token 走请求头而非 body**，且没有 `Authorization`。

刷新后：

```js
c.lastRefreshTime = Date.now();
this.calculateExpiresAt(c);   // 用响应里的 expires_in 重算
```

### 9.3 抑制头（无认证场景）

登录态探测 / 登出等接口会显式关闭默认注入：

```js
[HTTP_HEADER_NO_AUTHORIZATION]: "true",
[HTTP_HEADER_NO_USER_ID]:      "true",
[HTTP_HEADER_NO_ENTERPRISE_ID]:"true",
[HTTP_HEADER_NO_DEPARTMENT_INFO]: "true",
[HTTP_HEADER_NO_TENANT_ID]:    "true",
```

常量表：

```js
HTTP_HEADER_AUTH_METHOD            = "X-Auth-Method"
HTTP_HEADER_DEPARTMENT_INFO        = "X-Department-Info"
HTTP_HEADER_DOMAIN                 = "X-Domain"
HTTP_HEADER_ENTERPRISE_ID          = "X-Enterprise-Id"
HTTP_HEADER_ID_SOURCE              = "X-Id-Source"
HTTP_HEADER_NO_AUTHORIZATION       = "X-No-Authorization"
HTTP_HEADER_NO_DEPARTMENT_INFO     = "X-No-Department-Info"
HTTP_HEADER_NO_ENTERPRISE_ID       = "X-No-Enterprise-Id"
HTTP_HEADER_NO_TENANT_ID           = "X-No-Tenant-Id"
HTTP_HEADER_NO_USER_ID             = "X-No-User-Id"
HTTP_HEADER_SKIP_AUTH_INTERCEPTOR  = "X-Skip-Auth-Interceptor"
HTTP_HEADER_TENANT_ID              = "X-Tenant-Id"
HTTP_HEADER_USERINFO               = "X-Userinfo"
HTTP_HEADER_USER_ID                = "X-User-Id"
```

### 9.4 登录流程（OneID OAuth 2 隐式换 token）

```
GET  /signin/switch/login?platform=app        → session_state
GET  /signin/oneid/exchange?session_state=&code=[&type=wecom]  → ticket
GET  /signin/finalize?ticket=&response_type=token&session_state=&require_seat=true
                                              → { access_token, refresh_token, expires_in, refresh_expires_in, enterprise_id }
```

`require_seat=true` 表示必须占用席位（付费席位校验）。

企微登录额外走 `type=wecom`，并有独立刷新端点 `/oneid/authz/wb/wecom/token/refresh`。

---

## 10. 凭证与进程池

`main/cli-prewarm-pool.js` 维护 CLI 子进程预热池，避免每次会话冷启动：

| 常量 | 值 | 含义 |
|---|---|---|
| `_` | 5e3 | 启动 ACK 超时 |
| `v` | 18e4 | 单次预热总超时 |
| `y` | 3e3 | 快超时 |
| `b` | 3e4 | 中超时 |
| `x` | 1e4 | 首次健康探测延迟 |
| `S` | 1e4 | 异常退出退避 |
| `C` | 6e4 | 长退避 |
| `w` | 2e4 | 健康探测周期 |
| `T` | 48e4 | 预热会话上限寿命 |
| `E` | 2e3 | 健康探测超时 |
| `D` | 9e5 | 空闲 TTL（15 min） |
| `O` | 20 | 池大小上限 |

凭证通过 **IPC 行协议**推送给子进程（`sendIpcLine(socketPath, {cmd:'ping'})` 做健康探测），不落盘。

环境变量白名单（部分）直接透传给 CLI：

```
WORKBUDDY_VLM_CHAT_URL / WORKBUDDY_VLM_AUTH_TOKEN / WORKBUDDY_VLM_CONTEXT / WORKBUDDY_VLM_MODEL
CODEBUDDY_QIMEI36
ACC_PRODUCT_CONFIG_PATH / ACC_PRODUCT_CONFIG_V3
WECOM_CLI_ACCESS_TOKEN / WECOM_CLI_BASE_URL ...
```

---

## 11. 遥测

`renderer/assets/aegis-bootstrap-*.js`：

```js
var t = {
  main:            { enabled: true, projectId: `SDK-be57229bcd6dfdc5c270`, reportUrl: `https://galileotelemetry.tencent.com/collect` },
  "workbuddy-main":{ enabled: true, mode: `workbuddy-main`, version: `0.0.1` },
  widget:          { enabled: true, projectId: `SDK-13929b52c12b28f285ff`, reportUrl: `...` },
  webview:         { enabled: true, projectId: `SDK-0c8d8c5d002af41730b2`, reportUrl: `...` },
};
```

OTLP 端点派生：

```js
collectUrl: `${aegisEndpoint}/collect`,
logsUrl:    `${endpoint}/v1/logs`,
metricsUrl: `${endpoint}/v1/metrics`,
tracesUrl:  `${endpoint}/v1/traces`,
```

上报身份：`{ userId, version, patchName, projectId, reportUrl }`，session 建立后回填 `sessionId`。

另有独立遥测模块：

| 文件 | 用途 |
|---|---|
| `main/prompt-trace-reporter.js` | Prompt 链路追踪 |
| `main/perf-metrics.js` | 性能指标 |
| `main/report-install-update-outcome.js` | 安装/更新结果 |
| `main/automation-failure-galileo.js` | 自动化失败上报 |
| `renderer/assets/renderer-trace-service-*.js` | 前端 trace |

---

## 12. 与官方/第三方网关对接的可行性要点

如果目标是让 WorkBuddy 客户端指向自建网关（如 CLIProxyAPI），需要满足：

1. **实现 `POST /v2/chat/completions`**，返回 OpenAI Chat Completions 兼容的 SSE 流。
2. **回显 `Acp-Connection-Id`**（会话走 ACP 时）。
3. **接受上述全部请求头**，其中 `Authorization: Bearer` 是唯一鉴权凭据；`X-User-Id` 等仅为路由/审计信息。
4. **SSE 保活**：服务端需在 60s 内至少发一次数据（建议 15~30s 发一次 `: keepalive` 注释），否则客户端判定超时重连。
5. **支持 `POST /api/v1/acp/bootstrap`**（重连路径）。
6. **`X-Device-Token` / `X-Device-Id-List` 可不校验**，客户端本身 fail-open。
7. 覆盖网关地址可通过环境变量 `WORKBUDDY_VLM_CHAT_URL` 或 `getGatewayEndpoint` 注入。

---

## 13. 安全设计观察

**做得好的**：

- 本地 VLM 代理强制 loopback + 拒绝 `Origin`，阻断浏览器跨站调用
- 会话上下文用 HMAC-SHA256 + `timingSafeEqual`，防篡改防时序
- 上游转发剥离客户端 `Authorization`，防止凭据外泄
- `redirect: manual`，不跟随重定向
- 指纹头只注入官方域名白名单
- Turing token 3s 超时后 fail-open，不阻塞主流程
- Qimei 缓存原子写（tmp + rename）
- 扩展包校验 Ed25519 签名 + SHA256 完整性

**值得注意的**：

- `X-IDE-Version` 在 `applyGatewayHeaders` 中被硬编码兜底为 `0.0.0`，若 `buildVlmGatewayHeaders` 未先执行则会丢失真实版本
- `X-Private-Data: true` 是客户端自声明，服务端是否据此脱敏无从验证
- Turing `channelId` 与 Qimei `appKey` 均为明文硬编码在 `product.json`，可被复制用于伪造设备身份
- 遥测采样率恒 100%（`X-B3-Sampled: 1`），无节流
- `x-requested-with: XMLHttpRequest` 是历史遗留的 CORS 兼容写法，对服务端鉴权无实际意义

---

## 14. 附录：关键常量速查

### 14.1 超时

| 名称 | 值 |
|---|---|
| ACP 心跳超时 | 60s |
| ACP 心跳巡检 | 10s |
| ACP 连接超时 | 30s |
| ACP POST 超时 | 30s |
| ACP DELETE 超时 | 5s |
| 重连初始延迟 | 1s |
| 重连最大延迟 | 30s |
| 重连抖动 | ±25% |
| VLM 上游超时 | 9.5 min |
| VLM 请求体上限 | 32MB |
| Device token 查询 | 3s |
| Turing 请求 | 15s |
| Qimei 子进程 | 60s |
| Qimei getAsync 竞争 | 5s |

### 14.2 周期

| 名称 | 值 |
|---|---|
| Turing token 刷新 | 5 min |
| Turing 失败退避 | 30s → 5 min |
| Qimei 缓存有效期 | 7 天 |
| 企业模型策略 | 5 min |
| 扩展目录 | 15 min |
| CLI 池空闲 TTL | 15 min |
| CLI 池健康探测 | 20s |
| Computer Use 轮询 | 800ms |
| 麦克风权限轮询 | 4s |

### 14.3 硬编码凭据

| 项 | 值 |
|---|---|
| Qimei AppKey (win32) | `0WIN070JLSH64IEE` |
| Qimei AppKey (darwin) | `0MAC070JLSCWV1CM` |
| Turing ChannelId | `109144` |
| Aegis ProjectId (main) | `SDK-be57229bcd6dfdc5c270` |
| Aegis ProjectId (widget) | `SDK-13929b52c12b28f285ff` |
| Aegis ProjectId (webview) | `SDK-0c8d8c5d002af41730b2` |
| 微信分享 AppID | `wx31d4d71eb5f8c69e` |

---

*本报告基于静态代码审计，所有结论均可通过解包后的源码定位复核。解包产物位于 `H:\Aiworks\CLIProxyAPI-plugin-dev\.wb-analysis\asar\`（12,930 文件）。*
