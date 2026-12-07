# WorkBuddy 5.12.3 — 抓包交叉验证报告

> 方式：mitmproxy 12.3.1 中间人抓包，客户端真实流量
> 时间：2026-12-07 16:57 ~ 17:00
> 样本：191 条请求，覆盖 4 个域名
> 对照：`WorkBuddy-模型请求身份识别分析.md`（静态分析）

---

## 0. 结论摘要

**静态分析准确率：约 90%。发现 3 处需要修正。**

| 项 | 静态分析 | 实测 | 判定 |
|---|---|---|---|
| UA 重复段 `WorkBuddy/5.12.3 WorkBuddy/5.12.3` | 预测存在 | **完全一致** | ✅ |
| `x-device-token` (Turing) | 预测存在 | **1194 字节 `v3:` 前缀** | ✅ |
| 模型请求无签名 | 预测无 | **确认无** | ✅ |
| 全部 X-* 身份头 | 预测存在 | **完全一致** | ✅ |
| `x-private-data` | 预测 `true` | **实测 `false`** | ⚠️ 修正 |
| `x-client-platform` | 预测 `win` | **实测 `windows`** | ⚠️ 修正 |
| `X-Device-Id-List` (Qimei) | 预测在头里 | **头里 0 次，在遥测 body 里** | ❌ 重大修正 |

---

## 1. 实测模型请求完整头部

### 1.1 主对话请求（`POST /v2/chat/completions`）

```http
POST https://www.workbuddy.cn/v2/chat/completions

accept: application/json
content-type: application/json
x-conversation-id: 6d635708-7e54-4c1e-829a-228834dd80e3
x-agent-purpose: conversation
x-agent-intent: craft
x-agent-runtime: local-agent
x-client-version: 5.12.3
x-client-platform: windows
x-client-product: WorkBuddy
x-private-data: false
x-ide-name: WorkBuddy
x-ide-type: WorkBuddy
x-ide-version: 5.12.3
x-domain: www.workbuddy.cn
x-user-id: <UID>
x-device-token: v3:AAAAAaJPuf+RH8cjOuxLQ...gOTpUQ==   (len=1194)
x-request-id: <UUIDV7>
x-conversation-message-id: <UUIDV7>
x-conversation-request-id: <UUIDV7>
traceparent: 00-<TRACE_ID>-f147016aa22e1d26-01
b3: <TRACE_ID>-f147016aa22e1d26-1-9559356c708f799c
x-b3-traceid: <TRACE_ID>
x-b3-parentspanid: 9559356c708f799c
x-b3-spanid: f147016aa22e1d26
x-b3-sampled: 1
x-trace-id: <TRACE_ID>
x-product: SaaS
user-agent: WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0
authorization: Bearer <JWT RS256, 1655 字符>
```

### 1.2 与静态分析逐项对照

| 头 | 静态预测 | 实测 | 结果 |
|---|---|---|---|
| `x-ide-type` | `WorkBuddy` | `WorkBuddy` | ✅ |
| `x-ide-name` | `WorkBuddy` | `WorkBuddy` | ✅ |
| `x-ide-version` | appVersion | `5.12.3` | ✅ |
| `x-agent-intent` | `craft` | `craft` | ✅ |
| `x-agent-purpose` | `conversation` | `conversation`（标题生成时为 `conversation_topic`） | ✅ 补充 |
| `x-agent-runtime` | `local-agent` | `local-agent` | ✅ |
| `x-product` | `SaaS` | `SaaS` | ✅ |
| `x-private-data` | **`true`** | **`false`** | ❌ 修正 |
| `user-agent` | `WorkBuddy/<v> WorkBuddy/<v> CLI/<cli>` | 完全一致 | ✅ |
| `traceparent` | `00-<32hex>-<16hex>-01` | 格式一致 | ✅ |
| `b3` | `<trace>-<span>-1-<parent>` | 格式一致 | ✅ |
| `x-b3-sampled` | `1` | `1` | ✅ |
| `authorization` | `Bearer <accessToken>` | JWT RS256 | ✅ |

> **`x-private-data` 实测为 `false`**。静态分析里看到的是 `applyGatewayHeaders` 的**兜底值** `CU` 表里的 `true`，但实际请求前已被真实值 `false` 覆盖。这个头含义应该是"本次请求是否包含隐私数据"，随会话内容动态变化。

---

## 2. 重大修正：Qimei36 不在请求头里

### 2.1 事实

**191 条请求中，`X-Device-Id-List` 出现 0 次。**

静态分析认为：

```js
// main/module.app-server.js
var be = `X-Device-Id-List`;
e[be] = JSON.stringify({ qimei36: i, ... });
```

但实测从未发出。

### 2.2 真正的位置：遥测 body

`POST /v2/report` 的 payload：

```json
{
  "eventCode": "plugin_status",
  "timestamp": 1796633658541,
  "reportDelay": 0,
  "status": "info",
  "text": "manual",
  "isInterval": false,
  "timezone": "Asia/Shanghai",
  "qimei36": "<QIMEI36>",
  "userId": "<UID>",
  "username": "<NICKNAME>",
  "userNickname": "<NICKNAME>",
  "product": "SaaS",
  "releaseDate": 1796233772903,
  "commit": "ecf7b820832c1ea9d8139651012fe64f67514636",
  "ideName": "WorkBuddy",
  "ideType": "WorkBuddy",
  "ideVersion": "5.12.3",
  "machineId": "<MACHINE_GUID>",
  "sessionId": "4811fc6b-17d2-4f42-97db-523610ed40ec",
  "gpuModel": "Intel(R) UHD Graphics 630",
  "extName": "workbuddy-desktop",
  "extVersion": "5.12.3",
  "os": "win32",
  "arch": "x64",
  "osVersion": "10.0.22000",
  "cpuModel": "Intel(R) Core(TM) i3-10100 CPU @ 3.60GHz",
  "cpuCores": 8,
  "memorySize": 7
}
```

### 2.3 这意味着什么

**指纹的投递通道变了：**

```
❌ 静态分析以为：模型请求头 X-Device-Id-List
✅ 实际：遥测接口 body 的 qimei36 字段
```

**遥测 payload 里的指纹比预想的更全**：

| 字段 | 值 | 指纹强度 |
|---|---|---|
| `qimei36` | `<QIMEI36>` | 腾讯设备唯一 ID |
| `machineId` | `<MACHINE_GUID>` | 系统 MachineGuid |
| `gpuModel` | `Intel(R) UHD Graphics 630` | **硬件指纹** |
| `cpuModel` | `Intel(R) Core(TM) i3-10100 CPU @ 3.60GHz` | **硬件指纹** |
| `cpuCores` | 8 | 硬件配置 |
| `memorySize` | 7 (GB) | 硬件配置 |
| `osVersion` | `10.0.22000` | 系统版本 |
| `commit` | `ecf7b820832c...` | **构建指纹** |
| `sessionId` | UUID | 会话 |

**硬件指纹组合的熵极高**：GPU + CPU + 核心数 + 内存 + OS 版本，几乎唯一标识一台机器。

### 2.4 为什么头里没有

从代码看，`X-Device-Id-List` 的注入条件是：

```js
i || o ? e[be] = JSON.stringify({...}) : logger.warn("qimei36 unavailable, X-Device-Id-List omitted ...");
```

`i` 来自 `qimei36Resolver.resolve()` 或 `process.env.CODEBUDDY_QIMEI36`。

实测日志显示 `CODEBUDDY_QIMEI36` 环境变量**不存在**（grep 0 命中），说明走的是 resolver 路径。但头仍然没发。

**最可能的解释**：这个头只在**特定接口**注入（如登录/激励归因），不是全局注入。而实测期间没有触发那些接口。静态分析把"注入能力"误判成了"全局注入"。

---

## 3. JWT 结构（实测）

### 3.1 Header

```json
{
  "alg": "RS256",
  "kid": "myfEzp783Ki_JCx8Vnc3X_ix6jZrb6Cf5OMkGZMPI3s",
  "typ": "JWT",
  "ver": "v2"
}
```

### 3.2 Payload

```json
{
  "acr": "0",
  "allowed-origins": ["*"],
  "app_type": "codebuddy",
  "aud": "account",
  "auth_time": 1796613061,
  "azp": "console",
  "ctx": { "client_host": "<CLIENT_IP>" },
  "email": "",
  "email_verified": false,
  "exp": 1799053125,
  "federated": {},
  "iat": 1796633925,
  "iss": "https://www.workbuddy.cn/auth/realms/copilot",
  "jti": "9ae314ce-3d69-4851-88d2-7115f6f96c35",
  "login_method": "wechat",
  "nickname": "<NICKNAME>",
  "preferred_username": "<PHONE>",
  "realm_access": { "roles": ["offline_access", "default-roles", "uma_authorization"] },
  "resource_access": {
    "account": { "roles": ["view-profile", "manage-account-links", "manage-account"] }
  },
  "scope": "acr offline_access ..."
}
```

### 3.3 关键观察

**① `ctx.client_host` 记录了登录时的客户端 IP**

```
"ctx": { "client_host": "<CLIENT_IP>" }
```

这是**登录时**的 IP。如果之后请求的 IP 变了，服务端可以对比出"账号被转移"。

**② `login_method: "wechat"`**

登录方式记录在 token 里，服务端能知道这个账号是怎么登录的。

**③ `jti` 是 token 唯一 ID**

可用于吊销和重放检测。

**④ `exp - iat = 1799053125 - 1796633925 = 2,419,200 秒 = 28 天**

accessToken 有效期 **28 天**，比预想的长。

**⑤ `iss` 是 Keycloak 风格**

`https://www.workbuddy.cn/auth/realms/copilot` —— 这是标准 Keycloak realm 路径。说明 WorkBuddy 的账号系统基于 Keycloak。

**⑥ `kid` 是固定的**

`myfEzp783Ki_JCx8Vnc3X_ix6jZrb6Cf5OMkGZMPI3s` —— 服务端公钥 ID，说明有密钥轮换机制。

---

## 4. `x-device-token` 实测结构

### 4.1 长度与前缀

```
v3:AAAAAaJPuf+RH8cjOuxLQ...gOTpUQ==
```

| 属性 | 值 |
|---|---|
| 前缀 | `v3:` |
| 总长度 | **1194 字符** |
| Base64 部分 | 1190 字符 |
| 解码后 | 约 **892 字节** |

### 4.2 结构推断

```
v3:  <base64(892 字节二进制)>
```

内部分段（从字符串可见 `#0#` 分隔）：

```
AAAAAaJPuf+RH8cjOuxLQ...Fh1W
#0#
I9w84y2wpTaNZkwWf74T32qIhmzpKJnN2/ZkgSUtbj1xoZpSveH7OkRsXeTQLZbX20KebGQSPCCGIQe3Pl5bQyvirHvlAX4XnrY2HqdvnRnVQ98h2XpMN67yUBIAFIjeoGXqvPwqAy77ktGFq/PG3PQpKKbE6LJ3mDu1oLC2D0rMXo9GvqsNjf8ctbeR6hwNbpSYWOYgkP752ey1YxS8JVhZA3y3iXzXto6fMapa2EZx93PkTQkK3nxq9JzINmpHh+0pb4hQxF1269cO29K+s2dGZOYrF5YRnUXBjFCLGUBS5v4JWtaJm2UkYtRVevNE5EC5j/FxAvEONyPgSnM1ERTn7+2r4Thnz7b5GKpJl66KA18m89fvQ/K2+kW2s73adcQZKjen6bRKvQeVmAcrtEfG2LgWdsH7cOQlRicBQlNMbmaStlbSHuaeMm9xMxNvrkMjnzdUKpkRcUeewX376w==
```

**两段式结构**：`<载荷>#0#<签名/密文>`

第一段较短（约 60 字符），第二段很长（约 1120 字符）。推测：

- 第一段：设备标识 / 时间戳 / 序号
- `#0#`：版本或分隔符
- 第二段：加密的设备信息 + 签名

### 4.3 对比静态分析

静态分析只说了"Turing token，channelId 109144，5 分钟刷新"，**没预测到 `v3:` 前缀和 `#0#` 分段**。这是抓包才能看到的细节。

---

## 5. 域名与接口实测

### 5.1 域名分布

| 域名 | 请求数 | 说明 |
|---|---|---|
| `www.workbuddy.cn` | 146 | 主 API |
| `galileotelemetry.tencent.com` | 37 | 遥测 |
| `static.workbuddy.cn` | 6 | 静态资源 |
| `download.codebuddy.cn` | 3 | 下载 |

**没有**出现 `copilot.tencent.com`。模型请求实际打到 `www.workbuddy.cn/v2/chat/completions`，不是静态分析里写的 `copilot.tencent.com/v2/chat/completions`。

> **修正**：`copilot.tencent.com` 是**默认兜底地址**（`yU` 常量），实际由 `getGatewayEndpoint()` 动态决定，当前指向 `www.workbuddy.cn`。

### 5.2 带 `x-device-token` 的接口（节选）

```
12  /v2/user/cloudagent/conversations
 6  /console/as/conversations/{id}
 6  /console/as/projects/{id}/conversations
 6  /v2/report
 5  /api/v2/open-platform/buddy/entrance
 4  /portal/msg-center/message/summary
 4  /console/agent-gateway/genie-baas/mcp
 4  /console/agent-gateway/netdrive/mcp
 4  /community/mcp
 4  /v2/chat/busy
 3  /v2/chat/completions
 3  /v2/billing/meter/checkin-activity-status
 2  /console/as/conversation-sync/devices/online
 2  /edge-cloud/credentials
 1  /v2/plugin/account
```

**113 条请求带 device token**，覆盖所有主要业务接口。

> **注意** `/console/as/conversation-sync/devices/online` —— 这个接口名字直接说明**有多设备在线同步机制**。

### 5.3 遥测接口

```
POST https://galileotelemetry.tencent.com/v1/metrics
POST https://galileotelemetry.tencent.com/collect
user-agent: genie-monitor/1.0.0
accept-encoding: br, gzip, deflate
```

**遥测 UA 是 `genie-monitor/1.0.0`**，与主请求 UA 完全不同。

---

## 6. 模型请求体实测

### 6.1 标题生成请求（`wb-lite` 模型）

```json
{
  "model": "wb-lite",
  "messages": [{
    "content": "Generate a concise, sentence-case title (3-7 words) ..."
  }]
}
```

`x-agent-purpose: conversation_topic` —— 这是**辅助请求**，用便宜的 `wb-lite` 模型。

### 6.2 主对话请求（`deepseek-v4.1-flash`）

```json
{
  "model": "deepseek-v4.1-flash",
  "messages": [{
    "content": "This conversation is powered by DeepSeek-V4.1-Flash\n\nYour main goal is to follow the USER's instructions..."
  }]
}
```

**注意**：实际用的是 **Chat Completions** 格式（`messages` 数组），不是静态分析推测的 Responses API。

> **修正**：静态分析看到的 Responses API 代码是 SDK 内置能力，但 WorkBuddy 主链路走的是 `/v2/chat/completions` + `messages` 格式。

### 6.3 SSE 响应格式

```
: heartbeat
data: {"id":"...","model":"deepseek-v4.1-flash","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":"","function_call":null,"refusal":"","tool_calls":[],"extra_fields":null},"logprobs":null,"finish_reason":""}],"usage":null}
```

**关键特征**：

1. **`: heartbeat` 注释行** —— 验证了静态分析的"服务端靠注释保活"判断
2. **`reasoning_content` 字段** —— DeepSeek 系模型特有
3. **`extra_fields: null`** —— WorkBuddy 扩展字段
4. **`refusal: ""`** —— 标准 OpenAI 字段

### 6.4 usage 中的计费字段

```json
"usage": {
  "prompt_tokens": 558,
  "completion_tokens": 14,
  "total_tokens": 572,
  "prompt_tokens_details": {
    "cached_tokens": 551
  },
  "prompt_cache_hit_tokens": 551,
  "prompt_cache_miss_tokens": 7,
  "cache_read_input_tokens": 0,
  "cache_creation_input_tokens": ...
}
```

**`prompt_cache_hit_tokens: 551`** —— 551/558 的 prompt 命中缓存，这是**成本优化的核心**。

---

## 7. 抓包揭示的新发现

### 7.1 `x-conversation-message-id` == `x-request-id`

```
x-request-id:             <UUIDV7>
x-conversation-message-id: <UUIDV7>
```

**两者值完全相同**。静态分析以为是两个独立 UUID（各自 `randomUUID()`），实际是同一个。

这说明 `applyGatewayHeaders` 里的：

```js
e.set("X-Conversation-Message-ID", randomUUID());
e.set("X-Request-ID", randomUUID());
```

在 WorkBuddy 实际调用路径中被**同一个 ID 覆盖**了。

### 7.2 UUID 是 v7 格式

```
<UUIDV7>
```

开头 `<UUIDV7>` 是**时间戳前缀** —— 这是 **UUIDv7**，不是 v4。

静态分析里写的 `randomUUID()` 是 v4，实际用的是 v7（时间有序）。

### 7.3 `x-agent-purpose` 有多个值

| 值 | 场景 |
|---|---|
| `conversation` | 主对话 |
| `conversation_topic` | 标题生成 |

静态分析只看到 `conversation`。

### 7.4 遥测 UA 独立

```
genie-monitor/1.0.0
```

这是遥测专用 UA，与 `WorkBuddy/5.12.3 ...` 完全分开。

### 7.5 多设备在线接口

```
/console/as/conversation-sync/devices/online
```

直接证明服务端有**多设备在线状态同步**能力——这正是账号风控的"多设备检测"数据源。

---

## 8. 对"官方如何识别非官方客户端"的实测验证

### 8.1 静态分析的三个核心判断，全部验证成立

| 判断 | 实测证据 |
|---|---|
| **模型请求无签名** | 抓到的请求里没有任何 signature/hmac/attest 字段 |
| **UA 重复段是刻意特征** | `WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0` 完全一致 |
| **Turing token 是最强信号** | 1194 字符动态 token，覆盖 113 条请求 |

### 8.2 但识别难度比静态分析估计的**更低**

静态分析认为 Qimei36 在请求头里，所以"非官方客户端缺 `X-Device-Id-List`"是一个判别点。

**实测证明这个头根本不在请求里**。所以：

```
❌ 错误的识别假设：
   官方靠"请求头里有没有 qimei36"识别

✅ 实际：
   模型请求头里根本没有 qimei36
   qimei36 只出现在 /v2/report 的 body 里
```

**这意味着**：一个只发 `/v2/chat/completions` 的客户端，**永远不会发送 qimei36**。

官方如果要在模型请求路径上做设备识别，**只能依赖**：
1. `x-device-token`（Turing）—— 唯一在模型请求里的设备信号
2. JWT 里的 `ctx.client_host`（登录 IP）
3. 请求频率/行为

### 8.3 最关键的发现

**`x-device-token` 是模型请求路径上唯一的设备指纹。**

```
模型请求可用的设备信号清单（实测）：
  ✅ x-device-token     (Turing, 1194 字符, 5min 刷新)
  ✅ x-user-id          (账号 ID)
  ✅ authorization      (JWT, 含 ctx.client_host)
  ❌ x-device-id-list   (不存在)
  ❌ qimei36            (不存在)
  ❌ machineId          (不存在)
  ❌ 硬件指纹           (不存在)
```

所以**如果要模拟官方客户端发模型请求，最关键的单一字段就是 `x-device-token`**。

---

## 9. 修正清单

| # | 静态分析 | 实测 | 影响 |
|---|---|---|---|
| 1 | `x-private-data: true` | `false` | 低（语义是动态的） |
| 2 | `x-client-platform: win` | `windows` | **中**（值不对会露馅） |
| 3 | `X-Device-Id-List` 在请求头 | 在遥测 body | **高**（识别假设要改） |
| 4 | 模型网关 `copilot.tencent.com` | `www.workbuddy.cn` | 中（默认值 vs 实际值） |
| 5 | 请求体 Responses API | Chat Completions | **高**（格式完全不同） |
| 6 | `X-Request-ID` ≠ `X-Conversation-Message-ID` | **相同** | 中 |
| 7 | UUID 是 v4 | **v7**（时间有序） | 低 |
| 8 | `x-agent-purpose` 只有 `conversation` | 还有 `conversation_topic` | 低 |
| 9 | Turing token 无格式描述 | `v3:` 前缀 + `#0#` 分段 | 中 |
| 10 | accessToken 有效期未提 | **28 天** | 低 |

---

## 10. 附录：完整请求样本

### 10.1 模型请求（精简）

```http
POST /v2/chat/completions HTTP/1.1
Host: www.workbuddy.cn
accept: application/json
content-type: application/json
x-conversation-id: 6d635708-7e54-4c1e-829a-228834dd80e3
x-agent-purpose: conversation
x-agent-intent: craft
x-agent-runtime: local-agent
x-client-version: 5.12.3
x-client-platform: windows
x-client-product: WorkBuddy
x-private-data: false
x-ide-name: WorkBuddy
x-ide-type: WorkBuddy
x-ide-version: 5.12.3
x-domain: www.workbuddy.cn
x-user-id: <UID>
x-device-token: v3:...（1194）
x-request-id: <UUIDV7>
x-conversation-message-id: <UUIDV7>
x-conversation-request-id: <UUIDV7>
traceparent: 00-<TRACE_ID>-f147016aa22e1d26-01
b3: <TRACE_ID>-f147016aa22e1d26-1-9559356c708f799c
x-b3-traceid: <TRACE_ID>
x-b3-parentspanid: 9559356c708f799c
x-b3-spanid: f147016aa22e1d26
x-b3-sampled: 1
x-trace-id: <TRACE_ID>
x-product: SaaS
user-agent: WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0
authorization: Bearer eyJhbGciOiJSUzI1NiIsImtpZCI6...

{"model":"deepseek-v4.1-flash","messages":[{"role":"system","content":"..."},{"role":"user","content":"..."}],...}
```

### 10.2 遥测请求（指纹载体）

```http
POST /v2/report HTTP/1.1
Host: www.workbuddy.cn
content-type: application/json;charset=UTF-8
x-device-token: v3:...
x-client-version: 5.12.3
x-client-platform: windows
x-client-product: WorkBuddy
user-agent: WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0
x-product: SaaS
x-user-id: <UID>
x-domain: www.workbuddy.cn
authorization: Bearer ...

{"eventCode":"plugin_status","qimei36":"<QIMEI36>","machineId":"1044ed0b-...","gpuModel":"Intel(R) UHD Graphics 630","cpuModel":"Intel(R) Core(TM) i3-10100 CPU @ 3.60GHz",...}
```

---

## 11. 抓包环境说明

| 项 | 值 |
|---|---|
| 工具 | mitmproxy 12.3.1 |
| 监听 | `127.0.0.1:8080` |
| CA | 安装到用户 Root store（机器 store 需管理员） |
| 客户端 | WorkBuddy 5.12.3，通过客户端设置页"手动配置"代理 |
| 客户端 CA 策略 | `resolveTrustedCAs` 合并 bundled(146) + system(277) + extra(1) = 296 |
| 采样时段 | 2026-12-07 16:57 ~ 17:00 |
| 请求总数 | 191 |

**注意**：客户端 `winStore=0`，说明它没读 Windows 证书存储，而是读 Node 的 `tls.getCACertificates`。用户级安装的 CA 能生效是因为走了 system CA 通道。

---

*原始数据：`.wb-analysis/capture/all.ndjson`、`all1.ndjson`、`model.ndjson`、`device.ndjson`、`auth.ndjson`；抓包脚本 `.wb-analysis/capture_wb.py`。*
