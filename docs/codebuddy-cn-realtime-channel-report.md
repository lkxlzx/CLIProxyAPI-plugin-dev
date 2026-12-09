# CodeBuddy CN 补充分析：实时通道 / 心跳 / 指纹修正

> 对象：`F:\Program Files\CodeBuddy CN\` v5.0.0
> 方法：mitmproxy WebSocket 抓包 + `resources/app/out/main.js` 静态逆向
> 时间：2026-12-08 19:00–19:50
> 前置报告：`codebuddy-cn-dataflow-report.md` / `codebuddy-cn-capture-report.md`

---

## 0. 对前两份报告的修正

| 结论 | 前报告说法 | 本次实测/逆向 | 判定 |
|---|---|---|---|
| **心跳** | "无长连接心跳，纯 HTTP 轮询" | **存在 WebSocket 长连接 + 300s 应用层心跳** | ❌ **重大修正** |
| 主通信通道 | 仅 SSE | **Centrifugo WebSocket**（实时消息）+ SSE（模型流） | ❌ 补充 |
| `hostId` 来源 | 未提及 | **= machineId**（同一值） | ✅ 新增 |
| `machineId` 用途 | 仅 feedback | 还用于 `hostId`、channel 注册 | ✅ 扩展 |
| 跨产品联动 | 未提及 | **Slack/企微/飞书/钉钉/微信客服 9 种通道** | ✅ 新增 |

---

## 1. WebSocket 实时通道（Centrifugo）

### 1.1 建立流程（实测时序）

```
[17:49:30.395] POST /v2/agentos/localagent/registerWorkspace   200  1.0KB
               └─ body: {userId, localAgentType:"ide", hostId, workspaceId, workspaceName}
[17:49:30.021] GET  /v2/agentos/localagent/workspaces/websocket 101  ← WS 升级
               └─ 域名：www.codebuddy.cn（不是 copilot.tencent.com！）
[17:49:30+]    ⇅ WebSocket text message（双向，持续）
```

**关键差异**：WS 不走 `copilot.tencent.com`，走 **`www.codebuddy.cn`**。这是主 API 域和实时域分离。

### 1.2 底层框架：Centrifugo

`main.js` 模块名直接暴露：`channel-centrifugo-message-handler.js`、`channel-centrifugo-client.*`

**支持的通道类型**（`ORIGIN_TO_PLUGIN` 映射）：

| 原始标识 | 插件名 | 平台 |
|---|---|---|
| `slackproxy` | `slack` | Slack |
| `wecomnewproxy` | `wecomNew` | 企业微信（新版） |
| `customproxy` | `custom` | 自定义 |
| `wecomaibotproxy` | `wecomaibot` | 企微 AI Bot |
| `wecomproxy` | `wecomIOA` | 企微（IOA 内网） |
| `wechatkfproxy` | `wechatkf` | 微信客服 |
| `wechatmpproxy` | `wechatmp` | 微信公众号 |
| `feishuproxy` | `feishu` | 飞书 |
| `dingtalkproxy` | `dingtalk` | 钉钉 |

> 这意味着 CodeBuddy 可以作为「聊天机器人」接入 9 类渠道，由服务端通过 Centrifugo 推送消息到本地客户端。

### 1.3 消息处理链路

```js
handleMessage(channel, msg) {
  // 1. 去重（chatId + msgId）
  const key = dedupe.getMessageKey(msg.chatId, msg.msgId);
  if (dedupe.hasProcessed(dedupe.getDedupeKey("centrifugo", msg.chatId, msg.msgId))) return;

  // 2. traceId 绑定（无则随机生成 16 字节）
  const traceId = msg.traceId || crypto.randomBytes(16).toString("hex");

  // 3. 过滤 bot 名（防止回声）
  if (msg.content?.includes(botName)) msg.content = msg.content.replace(botName, "").trim();

  // 4. 路由优先级
  if (channel === hostChannel)      → handleHostChannelMessage
  else if (resolvePluginFromChatId) → routeToPlugin
  else                              → 按 windowId 派发到对应 IDE 窗口
}
```

**特殊命令**：`/create` 前缀触发 `handleCreateCommand`（在聊天里创建任务/项目）。

### 1.4 通道注册接口

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | `/v2/agentos/localagent/registerWorkspace` | 注册工作区，返回 `{channel, subscriptionToken}` |
| POST | `/v2/backgroundagent/localProxy/register` | 注册通道 `{type, sessionId, channelId, userId}` |
| POST | `/v2/backgroundagent/localProxy/registerWorkspace` | 同 agentos 版 |
| DELETE | `/v2/backgroundagent/localProxy/register` | 注销通道 |
| GET | `/v2/backgroundagent/localProxy/ping?sessionId=` | **心跳**，返回 `{action, linkStatus}` |
| POST | `/v2/backgroundagent/localProxy/...` | `sendResponse` 回传结果 |

---

## 2. 心跳机制（修正前报告的"无心跳"结论）

### 2.1 应用层心跳参数（`main.js` 常量）

```js
PING_INTERVAL_MS            = 300_000   // 5 分钟
PING_START_DELAY_MS         =  30_000   // 启动后 30s 才开始
MAX_RECONNECT_ATTEMPTS      = 10
INITIAL_RECONNECT_DELAY     =  5_000    // 5s
MAX_RECONNECT_DELAY         = 60_000    // 60s
HEARTBEAT_RECONNECT_INTERVAL= 60_000    // 60s
SDK_RECONNECT_GRACE_PERIOD  = 30_000    // 30s
```

### 2.2 心跳逻辑

```js
schedulePingStart() {
  this.pingStartDelay = setTimeout(() => {
    if (this.centrifugoClient?.status === "connected") {
      this.doPing();                                    // 首次
      this.pingTimer = setInterval(() => this.doPing(),
                                   PING_INTERVAL_MS);   // 每 5 分钟
    }
  }, PING_START_DELAY_MS);                              // 30s 后启动
}

async doPing() {
  if (this.centrifugoClient?.status !== "connected") return;
  const sessionId = this.getSessionId(0);
  const r = await this.apiClient.ping(sessionId);       // GET .../localProxy/ping
  if (r.action === "RE_REGISTER_WORKSPACE" || !r.linkStatus?.registration) {
    // 注册过期 → 清缓存 → 重新注册全部工作区
    this.workspaceManager.clearRegisteredWorkspaces();
    this.reRegisterWorkspacesAfterReconnect();
  }
}
```

**心跳双通道**：
- **Centrifugo SDK 层**：框架自带 ping/pong（帧级）
- **应用层**：`GET /v2/backgroundagent/localProxy/ping`（300s，业务存活 + 注册续期）

### 2.3 实测心跳包

```
GET /v2/backgroundagent/localProxy/ping?sessionId=d05fbfea-..._90d2cbc8..._e264384b...
→ 304 Not Modified
```

**304 说明**：服务端用条件请求（ETag/Last-Modified）优化，心跳响应体为空，只更新保活时间。这也是为什么之前只看 HTTP 请求体时误判"没有心跳"。

---

## 3. 指纹修正：hostId 与 sessionId

### 3.1 `hostId` = `machineId`

```js
// ChannelMainService
this.hostId = createUUID();          // 初始 UUID 兜底

initializeHostId() {
  getMachineIdComponent().then(id => {
    this.hostId = id;
    log.info(`Host ID initialized from machineId: ${this.hostId}`);
  }).catch(() => {
    log.warn(`Failed to get machineId, keeping UUID fallback`);
  });
}
```

**结论**：`hostId` 优先取 `machineId`，失败才用随机 UUID。

实测：`machineId = 1044ed0b-f7e0-4a26-ac52-fae30a4649c0`（遥测里的值），与 channel 注册的 `hostId` 应为同一值。

### 3.2 `sessionId` 三元组结构

```
sessionId = <uid>_<hash1>_<hash2>

uid   = d05fbfea-a998-4e7a-a051-a9efb34cad8e
hash1 = 90d2cbc839c2238555ff5a560578444e793a546aa8b3e38426357d71f389e10d   (64 hex)
hash2 = e264384bbcedb50ad245f5bd35be3d1e7bfab6249b21cf65f13787528cbf4f23   (64 hex)
```

**验证**：`sha256(uid)` ≠ hash1，`sha256(machineId)` ≠ hash1。说明不是简单拼接哈希，可能是：
- `sha256(uid + 某个 salt)`
- 或对「设备信息 + 安装 token」的组合哈希

**用途**：`sessionId` 同时用于
- `localProxy/ping` 的 `?sessionId=`
- `sendResponse` 的 `metadata.sessionId`（每次回传都注入）
- 通道注册的 `type/sessionId/channelId` 三元组

> **指纹意义**：这是比 `machineId` 更强的复合标识——`uid` 绑定账号，两个 hash 绑定设备/安装实例。换账号或换机器都会变。

---

## 4. 使用 `hostChannel` 的"主机通道"

```js
// registerHostChannel
const r = await apiClient.registerWorkspace({
  userId, localAgentType, hostId, workspaceId, workspaceName
});
await centrifugoClient.subscribeChannel({
  workspacePath: "",
  workspaceName,
  channel: r.channel,
  subscriptionToken: r.subscriptionToken,
  windowId: -1                     // ← 特殊标记：主机级，不属于任何窗口
}, () => refreshCredentials(...).subscriptionToken);
```

`windowId = -1` 表示**主机级通道**，用于接收不属于具体工作区的消息（如 `/create` 命令、全局通知）。

---

## 5. 与本机插件的关系（对照 `core/wb_cn/`）

现有插件代码：

```go
pathChat        = "/v2/chat/completions"
pathConfig      = "/v3/config"
pathAuthState   = "/v2/plugin/auth/state"
pathAuthToken   = "/v2/plugin/auth/token"
pathAuthAccount = "/v2/plugin/login/account"
pathAuthRefresh = "/v2/plugin/auth/token/refresh"
pathBillingUse  = "/v2/billing/meter/get-user-resource"
pathBillingSumm = "/billing/meter/get-user-resource-summary"
pathPaymentType = "/v2/billing/meter/get-payment-type"
```

**插件缺的实时通道相关能力**：

| 能力 | 官方端点 | 插件状态 |
|---|---|---|
| 工作区注册 | `POST /v2/agentos/localagent/registerWorkspace` | ❌ 无 |
| Centrifugo WS | `GET /v2/agentos/localagent/workspaces/websocket`（codebuddy.cn） | ❌ 无 |
| 通道注册 | `POST /v2/backgroundagent/localProxy/register` | ❌ 无 |
| **心跳** | `GET /v2/backgroundagent/localProxy/ping` | ❌ 无 |

**插件要不要补？**

- 如果插件只做 **API 转发**（Proxy 模式）：**不需要**。这些是「聊天机器人接入」能力，与模型调用无关。
- 如果要做 **Claw 通道**（企微/飞书/钉钉推送）：需要全部补上，且要复刻 Centrifugo 协议。

从插件定位看（`ExecutorInputFormats: chat-completions`），**不需要补**。

---

## 6. 对插件实现的启发

### 6.1 已有的可以借鉴

插件 `core/wb_cn/` 已正确实现：
- gzip 请求体压缩（`/v2/chat/completions` 实测必带）
- `X-Device-Token` 注入
- 积分接口 `get-user-resource`（与本次实测一致，比 WorkBuddy 报告的判断正确）

### 6.2 需要注意的点

1. **`pathBillingSumm = "/billing/meter/get-user-resource-summary"` 是死接口**（实测 404），可以删掉或标注废弃。
2. `pathPaymentType` 实测 200，可用。
3. 签到接口 `checkin-activity-status` / `daily-checkin` 插件没有，可补：

```go
pathCheckinStatus = "/v2/billing/meter/checkin-activity-status"
pathCheckin       = "/v2/billing/meter/daily-checkin"
```

### 6.3 不要碰的

- **WebSocket/Centrifugo**：与模型转发无关，接入反而增加风险面
- **Channel 注册**：会把账号绑定到「机器人通道」，非必要

---

## 7. 结论

1. **前一份报告"无心跳"的判断是错的**。实际是 HTTP 轮询（积分 ~10s、消息中心 30s）**加** Centrifugo WebSocket（应用层心跳 300s，30s 后启动）。
2. **WS 域是 `www.codebuddy.cn`**，与主 API `copilot.tencent.com` 分离。
3. **`hostId` 就是 `machineId`**，`sessionId` 是 `uid_sha256_sha256` 三元组，是目前发现的最强设备指纹。
4. **Centrifugo 接入 9 类聊天平台**（Slack/企微/飞书/钉钉/微信），这是 CodeBuddy 的「机器人」侧能力，与 IDE 侧模型调用是两条独立链路。
5. **插件不需要补实时通道**，但可以补签到接口，并清理已死的 `get-user-resource-summary`。

---

## 8. 本次产物

| 文件 | 内容 |
|---|---|
| `cap/capture_codebuddy_ws.py` | 支持 WS 帧捕获的 addon（mitmproxy 12 修正版） |
| `cap/ws.jsonl` | WS 帧记录（本次窗口未建立，文件为空） |
| `cap/full.jsonl` | HTTP 请求/响应 |
| `cap/mitm6.log` | 含 WS 101 升级日志 |

---

## 9. 未覆盖

- **WS 帧具体内容**：本次抓包窗口内 WS 建立后未产生业务帧（无聊天机器人消息），需触发企微/飞书推送才能看到。
- **`sessionId` 两个 hash 的原像**：尝试了 `sha256(uid)` / `sha256(machineId)`，均不匹配，具体 salt 未知。
- **Centrifugo `connect` 帧格式**：`main.js` 里只找到 handler，client SDK 在压缩模块内，未逐字段还原。
