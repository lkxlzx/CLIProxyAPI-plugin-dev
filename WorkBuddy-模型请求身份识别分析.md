# WorkBuddy Desktop 5.12.3 — 模型请求身份识别分析

> 核心问题：官方网关如何区分"官方客户端发的请求"和"第三方客户端模拟发的请求"
> 对象：`F:\Program Files\WorkBuddy\versions\5.12.3\resources\app.asar`
> 方式：静态审计，未运行客户端、未抓包
> 前置：`WorkBuddy-账号风控分析.md`、`WorkBuddy-风控与请求参数深度分析.md`

---

## 0. 直接结论

**客户端侧没有任何请求签名、attestation 或时间戳 HMAC。**

这是最关键的结论。完整验证如下：

| 检查项 | 结果 | 证据 |
|---|---|---|
| 模型请求 body 签名 | **无** | `VlmUpstream.send()` 无签名步骤 |
| 请求头 HMAC 签名 | **无** | 仅 `REMOTE_GATEWAY`（客户端当宿主时）用，非腾讯网关方向 |
| 时间戳 + nonce 防重放 | **无** | 只有 `X-Request-ID`（随机 UUID，非签名） |
| 请求体 attestation | **无** | 搜索 `attest` 零命中 |
| 双向 TLS（mTLS） | **无** | 标准 HTTPS |
| 硬件密钥签名 | **无** | — |
| 代码完整性校验挑战 | **无** | 无 challenge-response |

**所以：官方只能靠"多信号一致性"判断，而不是密码学证明。**

判断依据是**五组信号的交叉比对**。这五组信号中，最难伪造的不是请求头，而是**服务端下发的短期凭据**。

---

## 1. 官方能看到的客户端信号（按伪造难度排序）

### 1.1 第一梯队：服务端下发，无法本地伪造

#### ① ACP Session Token（最强）

模型请求的 `Authorization` **不是账号的 accessToken**，而是本地代理生成的**32 字节随机 token**：

```js
class VlmSessionLedger {
  acquire(sessionId, url) {
    let r = this.bySession.get(sessionId);
    if (!r) {
      let token = randomBytes(32).toString("base64url");     // 43 字符随机
      r = {
        token,
        metadata: { acpConnectionId: uuid(), conversationRequestId: uuid() },
      };
      this.bySession.set(sessionId, r);
      this.sessionByToken.set(token, sessionId);
    }
    return { url, token: r.token, context: this.envelope.sign({ sessionId }) };
  }
}
```

**关键**：这个 token 的长度和字符集（32 字节 base64url）与真实 accessToken（JWT，`eyJ...`）**完全不同**。

**但**——它最终会被 `Authorization: Bearer <accessToken>` 覆盖：

```js
send(e, t) {
  ...
  n.set("Authorization", "Bearer " + t);     // t = requireAccessToken(deps)，即真实 accessToken
  return this.fetchImpl(this.resolveUpstreamUrl(), { ... });
}

async forward(e) {
  let t = requireAccessToken(this.deps), n = await this.send(e, t);
  ...
}
```

所以最终发出去的不带 session token，只有 `x-workbuddy-mcp-context` 信封。

#### ② MCP Context 信封（HMAC 签名，但密钥本地随机）

```js
class VlmContextEnvelope {
  constructor(e = {}) {
    this.secret = Buffer.from(e.secret ?? randomBytes(32));
    if (this.secret.length < 32) throw Error("[Vlm] 上下文签名密钥至少 32 字节");
  }
  sign(e) {
    let n = Buffer.from(JSON.stringify({ sessionId: e.sessionId.trim() }), "utf8").toString("base64url");
    return `${n}.${this.digest(n).toString("base64url")}`;
  }
  digest(e) { return createHmac("sha256", this.secret).update(e).digest(); }
}
```

结构：`base64url({"sessionId":"..."}) + "." + base64url(HMAC-SHA256)`

**但密钥是进程内 `randomBytes(32)` 生成的**，完全不落盘，也不与服务端共享。所以：

- 这个签名**只对本地代理有意义**（防止本地进程伪造别人的会话）
- **服务端无法验证**，因为它不知道密钥
- 服务端只能验证"格式是否规范"

> **结论**：`x-workbuddy-mcp-context` 在服务端看来只是一个**格式化的 sessionId 容器**，不是可信凭证。

#### ③ Qimei36（原生 SDK，服务端有根）

这是第一个真正"服务端能验证"的信号：

```json
"qimei36AppKey": {
  "darwin": "0MAC070JLSCWV1CM",
  "win32":  "0WIN070JLSH64IEE"
}
```

- 由腾讯 `qimei.dll` 原生生成
- AppKey 与官方包绑定
- 服务端持有 AppKey 对应的密钥体系，**能验证 qimei36 是真实设备生成的**
- 缓存 7 天

**伪造难度**：高。需要提取 DLL 并复现算法，或者直接复用合法设备的 qimei36。

#### ④ TuringShield Device Token（T-Sec 风控，最强）

```json
"turingSdk": { "channelId": 109144 }
```

- 由 `TuringShieldSDK.dll` 原生生成
- 服务端向腾讯 T-Sec 风控服务校验
- 5 分钟刷新一次
- 绑定设备 + 运行环境 + 装机行为

**伪造难度**：最高。这不是简单的 ID，是**持续的风控评分 token**。

### 1.2 第二梯队：客户端自报，可伪造

#### ⑤ machineId（机器唯一标识）

```js
function machineId() {
  if (!E) {
    let t = { darwin: osxUuid, win32: winUuid, linux: linuxUuid }[platform()];
    E = (t ? t() : Promise.resolve(undefined)).then(t => t || generateUUUID());
  }
  return E;
}
```

| 平台 | 来源 | 说明 |
|---|---|---|
| macOS | `IOPlatformUUID` | 硬件 UUID |
| Windows | `MachineGuid` | 注册表 `HKLM\SOFTWARE\Microsoft\Cryptography` |
| Linux | `/etc/machine-id` | systemd 生成 |
| 兜底 | `randomUUID()` | 取不到时随机 |

**伪造难度**：低。`CLIENT_INFO_MACHINE_ID` 环境变量可以直接覆盖：

```js
getProcessEnvInfo() {
  for (let i of Object.keys(ENV_CLIENT_INFO_KEYS)) {
    let c = ENV_CLIENT_INFO_KEYS[i];
    c in process.env && process.env[c] && (t[i] = process.env[c]);
  }
}
```

#### ⑥ ClientInfo 全套自报字段

```js
ENV_CLIENT_INFO_KEYS = {
  machineId:          "CLIENT_INFO_MACHINE_ID",
  sessionId:          "CLIENT_INFO_SESSION_ID",
  platform:           "CLIENT_INFO_PLATFORM",
  platformVersion:    "CLIENT_INFO_PLATFORM_VERSION",
  productName:        "CLIENT_INFO_PRODUCT_NAME",
  applicationName:    "CLIENT_INFO_APPLICATION_NAME",
  productNameEn:      "CLIENT_INFO_PRODUCT_NAME_EN",
  productVersion:     "CLIENT_INFO_PRODUCT_VERSION",
  ideType:            "CLIENT_INFO_IDE_TYPE",
  pluginName:         "CLIENT_INFO_PLUGIN_NAME",
  pluginVersion:      "CLIENT_INFO_PLUGIN_VERSION",
  downloadChannel:    "CODEBUDDY_CLIENT_INFO_DOWNLOAD_CHANNEL",
  userAgentExtension: "CLIENT_INFO_USER_AGENT_EXTENSION",
}
```

全部可以通过环境变量注入。

#### ⑦ 全套 X-* 请求头

```js
X-IDE-Type:      "WorkBuddy"
X-IDE-Name:      "WorkBuddy"
X-IDE-Version:   appVersion
X-Product:       "SaaS"
X-Private-Data:  "true"
X-Agent-Intent:  "craft"
X-Agent-Purpose: "conversation"
X-Agent-Runtime: "local-agent" | "cloud-agent" | "agent-agent"
X-Model-ID:      modelId
x-codebuddy-request: "1"
x-requested-with: "XMLHttpRequest"
```

**伪造难度**：极低。全是字面量。

#### ⑧ User-Agent

UA 是**拦截器自动拼接**的：

```js
class UserAgentHttpInterceptor {
  initialize() {
    this.restOperations.interceptors.request.use(async t => {
      if (t.headers["X-Skip-User-Agent-Merge"]) {
        delete t.headers["X-Skip-User-Agent-Merge"];    // 跳过合并，保留原样
        return t;
      }
      t.headers.User-Agent = await this.buildUserAgent(t.headers.User-Agent || "");
      return t;
    });
  }
  async buildUserAgent(t = "") {
    let i = t ? [t] : [];
    let n = await this.clientInfoProvider.get() || {};
    let c = n.applicationName || n.productName;
    if (c) i.unshift(`${c}/${n.productVersion || "unknown"}`);
    if (n.platform) i.unshift(`${n.platform}/${n.platformVersion || "unknown"}`);
    if (n.userAgentExtension) i.push(n.userAgentExtension);
    return i.join(" ");
  }
}
```

拼接规则：

```
<原UA>                                  ← 如果调用方给了 UA
→ <platform>/<platformVersion> <原UA>
→ <productName>/<productVersion> <platform>/<platformVersion> <原UA>
→ ... <userAgentExtension>
```

最终形态（模型网关，`buildVlmGatewayHeaders`）：

```
WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/<cliVersion>
```

**注意**：`WorkBuddy/5.12.3` **重复两次**。这是刻意构造的特征——真实客户端才有这个重复。

**`X-Skip-User-Agent-Merge` 的意义**：某些内部请求需要保留原生 UA（如 OpenAI SDK 自带的 `OpenAI/NodeJS/x.y.z`），所以给了一个"跳过合并"的开关。**这是个可能被滥用的口子**，但也可能是官方调试用。

---

## 2. 官方识别非官方客户端的实际手段

### 2.1 三个可验证的强信号

| 信号 | 可验证性 | 官方能做什么 |
|---|---|---|
| **Qimei36** | ✅ 用 AppKey 验签 | 校验设备真实性、设备黑名单 |
| **TuringShield token** | ✅ T-Sec 服务校验 | 风控评分、设备画像、行为判定 |
| **accessToken 来源** | ✅ 服务端签发 | 哪个登录流程、什么设备 nonce、什么 IP |

### 2.2 服务端能做的交叉比对

```
同一个 accessToken
  ├── 登录时携带的 ww_device_nonce   （登录时上报）
  ├── 模型请求时的 Qimei36            （请求时上报）
  ├── 模型请求时的 Turing token       （请求时上报）
  ├── 模型请求的 IP                   （网络层）
  └── 请求频率 / 并发数               （网关）

判定逻辑（推断）：
  ① accessToken 有效但无 Qimei36 → 非官方客户端
  ② accessToken 有效但无 Turing token → 非官方客户端或 SDK 加载失败
  ③ Qimei36 与登录时设备不一致 → 账号被转移/共享
  ④ 同一 accessToken 在多个 IP 高频请求 → 共享账号
  ⑤ 请求节奏过于规整（如精确 1s 间隔）→ 脚本
```

### 2.3 关键：官方客户端会主动带这两个头

```js
var ve = "X-Device-Token",      // TuringShield
    be = "X-Device-Id-List";    // Qimei36

e[be] = JSON.stringify({
  ...(i ? { qimei36: i } : {}),
  ...(o ? { clickId: o, mediaCode: "yyb" } : {}),
});
e[ve] = turingToken;
```

**注入作用域**：

```js
e.r({
  id: "device-token",
  origins: () => i.getOrigins(),
  ownedHeaders: [ve, n],
  ...
});
```

只在官方域名白名单注入。所以：

- **官方客户端 → 一定有 `X-Device-Token` 和 `X-Device-Id-List`**
- **非官方客户端 → 几乎一定缺这两个**

这是**最直接的区分点**。

### 2.4 但它是 fail-open 的

```js
async function lookupDeviceRisk(e) {
  try { return await raceLookupTimeout(e.getResult()); } catch (e) {
    if (e instanceof DeviceTokenLookupTimeoutError && Date.now() - o >= a)   // 60s
      console.warn("[DeviceToken] lookup timed out; sending request without device token");
    throw e;
  }
}
```

Turing token 查询超时 3 秒后**请求照样发**。

```js
let n = this.qimei36Resolver ? "resolver" : "env";
if (!i && !o) this.logger.warn("[auth/state] qimei36 unavailable, X-Device-Id-List omitted ...");
```

Qimei36 拿不到也照样登录。

**这说明**：
- 官方**容忍**信号缺失（网络问题、DLL 加载失败、海外环境）
- 所以**不能简单用"缺头就封"**
- 需要结合频率、行为特征综合判定

---

## 3. 请求体的可识别特征

### 3.1 Responses API 的独有字段

WorkBuddy 主 Agent 走 **Responses API**，请求体包含一些 OpenAI 官方也有但组合特征明显的字段：

```js
{
  model, instructions, input, include, tools,
  conversation,                    // ← 非标准，WorkBuddy 扩展
  previous_response_id,
  prompt,
  temperature, top_p, truncation, max_output_tokens,
  tool_choice, stream,
  text: {
    format,                        // ← 结构化输出
    verbosity,                     // ← WorkBuddy 扩展
  },
  store,
  prompt_cache_retention,          // ← WorkBuddy 扩展
  prompt_cache_options,
  context_management,              // ← WorkBuddy 扩展
  parallel_tool_calls,
  reasoning: { effort, summary },
}
```

`conversation` + `context_management` + `prompt_cache_options` 的组合，是**WorkBuddy 特有的**。

### 3.2 模型 ID 白名单

`cli/product.json` 硬编码了模型清单。非官方客户端如果用官方模型 ID（如 `deepseek-v4.1-flash`），服务端可以：

- 校验该模型是否在用户套餐内
- 校验该用户是否有该模型的访问权限
- 校验调用频率是否符合套餐

### 3.3 `x-codebuddy-request: "1"`

这个头**只有官方客户端会发**：

```js
e.set("x-codebuddy-request", "1");
```

且是 `applyGatewayHeaders` 里硬编码的。这是一个非常廉价的判别点——但它同样容易伪造。

---

## 4. 客户端自身的"反非官方"机制（反向）

有意思的是，客户端作为**宿主**时会校验入站请求的合法性。这套机制值得参考，因为它展示了腾讯对于"什么算合法请求"的设计思路。

### 4.1 本地网关 HMAC 校验

```js
verifyHmac(t) {
  let i = this.getHeader(t, "x-signature"),
      n = this.getHeader(t, "x-timestamp"),
      c = this.getHeader(t, "x-nonce");
  if (!i || !n || !c || !this.hmacSecret) return false;

  let S = Number(n);
  if (isNaN(S) || Math.abs(Date.now() - S) > this.hmacTimeWindow) {
    this.logger.warn(`[cbc-kw=REMOTE_GATEWAY] HMAC timestamp out of window: ${n}`);
    return false;
  }

  let E = typeof t.body === "string" ? t.body : JSON.stringify(t.body);
  let I = createHmac("sha256", this.hmacSecret).update(`${n}${c}${E}`).digest("hex");
  return this.safeCompare(i, I);
}
```

**签名方案**：`HMAC-SHA256(timestamp + nonce + body)`，hex 输出。

**参数**：

```js
this.hmacTimeWindow = 3e5;   // 5 分钟窗口
```

**限流**：

```js
this.minuteLimiter = new RateLimiter(2, 6e4);    // 每分钟 2 次
this.hourLimiter   = new RateLimiter(12, 36e5);  // 每小时 12 次
```

### 4.2 双 time-based rate limiter

```js
class RateLimiter {
  constructor(maxTokens, refillIntervalMs) {
    this.maxTokens = maxTokens;
    this.refillIntervalMs = refillIntervalMs;
    this.tokens = maxTokens;
    this.lastRefill = Date.now();
  }
  canTry() { this.refill(); return this.tokens >= 1; }
  removeToken() { if (this.refill(), this.tokens >= 1) return this.tokens -= 1, true; return false; }
  refill() {
    let i = Math.floor((Date.now() - this.lastRefill) / this.refillIntervalMs) * this.maxTokens;
    if (i > 0) { this.tokens = Math.min(this.maxTokens, this.tokens + i); this.lastRefill = Date.now(); }
  }
}
```

注意 `refill()` 的算法：**按完整周期倍数补满**，不是逐 token 补充。即每分钟到点后直接重置为 maxTokens。这是"窗口重置"而非"令牌桶"。

### 4.3 认证降级顺序

```js
authenticate(t) {
  if (!this.enabled || findWebRelay(t.headers)) return true;   // ① 关闭时直通

  let i = t.query?.password;
  if (i && this.safeCompare(i, this.password)) return true;    // ② query 参数

  let n = this.getHeader(t, "cookie");
  if (n) {
    let t = this.parseCookie(n, "gateway_session");
    if (t && this.safeCompare(t, this.hashedPassword)) return true;   // ③ Cookie（哈希）
  }

  let c = this.getHeader(t, "authorization");
  if (c?.startsWith("Bearer ")) {
    let t = c.substring(7);
    if (this.safeCompare(t, this.password)) return true;        // ④ Bearer
  }

  let S = this.getHeader(t, g1.Z1);
  if (S && this.safeCompare(S, this.password)) return true;     // ⑤ 自定义头

  if (this.hmacSecret) return this.verifyHmac(t);               // ⑥ HMAC（优先级最低）
  return false;
}
```

全部用 `timingSafeEqual`：

```js
safeCompare(t, i) {
  let n = createHash("sha256").update(t).digest();
  let c = createHash("sha256").update(i).digest();
  return timingSafeEqual(n, c);
}
```

**先 SHA256 再比较**，规避长度差异导致的时序泄漏。

### 4.4 对腾讯网关方向的启示

这套机制的**存在**说明腾讯知道怎么做请求签名。但 **`hmacSecret` 只在本地网关设置，从未出现在腾讯网关方向**：

```js
setHmacSecret(t, i) {
  this.hmacSecret = t;
  if (i) this.hmacTimeWindow = i;
}
```

搜索 `hmacSecret` 的赋值为空——它在本地网关场景下都是可选的。

> **结论**：腾讯模型网关选择**不做客户端签名**，是因为收益不匹配成本。客户端是 Electron，代码完全可读可改，静态密钥毫无意义；而真正的风控依赖 Qimei 和 Turing 这两个原生 SDK 的服务端侧校验。

---

## 5. 官方区分非官方客户端的完整能力矩阵

| 手段 | 官方能做什么 | 强度 | 误伤风险 |
|---|---|---|---|
| Turing token 校验 | 设备黑名单、风控分 | ★★★★★ | 低（fail-open） |
| Qimei36 校验 | 设备真实性 | ★★★★ | 低 |
| 登录设备 nonce 比对 | 账号共享检测 | ★★★★ | 中（换设备正常） |
| Missing headers 检测 | 粗筛非官方 | ★★★ | 高（网络问题也会缺） |
| UA 指纹（重复段） | 细筛 | ★★ | 中（版本迭代会变） |
| 请求体字段组合 | 细筛 | ★★ | 中 |
| 请求节奏分析 | 脚本检测 | ★★★ | 低 |
| IP/并发限制 | 共享账号 | ★★★★ | 低 |
| 模型 ID 权限 | 越权访问 | ★★★★★ | 无 |

### 5.1 最可能的实际执行策略

基于代码观察，官方最可能采用的是**分层容忍**：

```
第一层（硬性）：
  accessToken 无效 → 401
  无该模型权限 → 403
  额度耗尽 → 429 + 14018

第二层（强信号，命中即处理）：
  Turing token 校验失败 → 降级到人工确认/限流
  Qimei36 与登录设备不符 → 标记账号共享

第三层（弱信号，累积观察）：
  缺 X-Device-Token/X-Device-Id-List → 记账，不立即处置
  UA 不匹配 → 记账
  请求节奏异常 → 记账
  累计 N 次 → 降级或封禁
```

**为什么不能硬性拒绝缺头请求**：客户端本身在 DLL 加载失败时不发这些头，官方必然见过大量合法用户缺头的情况。

---

## 6. 如果想对接官方网关，必须满足的条件

基于以上分析，一个"看起来像官方客户端"的请求需要：

### 6.1 必要条件（缺一不可）

| 项 | 值 | 可伪造性 |
|---|---|---|
| `Authorization: Bearer <accessToken>` | 真实登录获得 | 必须真实 |
| 登录流程走完（拿到有效 accessToken） | — | 必须真实 |
| 模型 ID 在套餐内 | — | 必须真实 |

### 6.2 强烈建议（影响识别概率）

| 项 | 值 |
|---|---|
| `X-Device-Token` | TuringShield token（需原生 SDK + channelId 109144） |
| `X-Device-Id-List` | `{"qimei36":"..."}`（需原生 SDK + AppKey） |
| `X-User-Id` / `X-Enterprise-Id` / `X-Tenant-Id` / `X-Domain` | 账号信息 |
| `X-IDE-Type` / `X-IDE-Name` | `WorkBuddy` |
| `X-IDE-Version` | 真实版本号 |
| `X-Product` | `SaaS` |
| `X-Private-Data` | `true` |
| `X-Agent-Intent` | `craft` |
| `X-Agent-Purpose` | `conversation` |
| `X-Agent-Runtime` | `local-agent` |
| `x-codebuddy-request` | `1` |
| `x-requested-with` | `XMLHttpRequest` |
| `User-Agent` | `WorkBuddy/<ver> WorkBuddy/<ver> CLI/<cliVer>` |
| `X-Conversation-ID` | UUID |
| `X-Conversation-Request-ID` | UUID |
| `X-Conversation-Message-ID` | UUID |
| `X-Request-ID` | UUID |
| `traceparent` | `00-<32hex>-<16hex>-01` |
| `b3` | `<trace>-<span>-1-<parent>` |
| `X-B3-TraceId` / `X-B3-SpanId` / `X-B3-ParentSpanId` / `X-B3-Sampled` | 对应 |
| `Accept-Encoding` | `identity` |
| `Content-Type` / `Accept` | `application/json` |

### 6.3 最容易露馅的四个点

**① 缺 Turing token**
非官方客户端拿不到 T-Sec 的 token。这是最硬的缺失。

**② UA 没有重复的 `WorkBuddy/5.12.3`**
```js
[`WorkBuddy/${n}`, `WorkBuddy/${n}`, ...r ? [`CLI/${r}`] : []].join(" ")
```
重复段是刻意特征。只写一次就会露馅。

**③ 请求体缺 `conversation` / `context_management` / `prompt_cache_options`**
这三个是 WorkBuddy Responses API 的扩展字段。

**④ `Accept-Encoding: identity`**
官方特意禁用压缩保流式实时性。用 `gzip` 会被识别。

---

## 7. 值得注意的设计取舍

### 7.1 为什么不做请求签名？

Electron 应用的所有 JS 都在 `app.asar` 里，**完全可读可改**。如果客户端持有签名密钥：

- 密钥在 JS 里 → 直接提取
- 密钥在原生 DLL 里 → 逆向提取
- 密钥可通过拦截内存 → 提取

**静态密钥方案在 Electron 架构下等于没有。**

### 7.2 为什么 Qimei / Turing 有效？

因为它们的**校验逻辑在服务端**：

```
客户端: 本地 DLL 生成 qimei36
服务端: 用 AppKey 对应的密钥体系验签
        ↓
必须同时具备：
  ① 真实的 DLL
  ② 真实的设备环境
  ③ 真实的时间/地域
```

设备 ID 本身可以被复制，但 **Turing token 是 5 分钟刷新一次的动态凭证**，且绑定了运行环境特征。

### 7.3 fail-open 的必然性

```js
// Turing 3 秒超时后照样发请求
// Qimei 缺失只 warn 不阻断
```

如果硬性要求这些头，会有大量合法请求被误杀：
- 海外用户（SDK 可能不支持）
- 企业网络（DLL 通信被拦）
- 系统版本过旧
- 安全软件拦截

所以官方只能在**服务端用这些信号做打分**，而不是**客户端做硬校验**。

### 7.4 `X-Skip-User-Agent-Merge` 是个口子

```js
if (t.headers["X-Skip-User-Agent-Merge"]) {
  delete t.headers["X-Skip-User-Agent-Merge"];
  return t;      // 完全保留调用方的 UA
}
```

这个头存在说明：**官方内部有需要保留原生 UA 的场景**（如 OpenAI SDK 用自己的 UA 做 telemetry）。这也意味着第三方的 UA 可以"原样"通过而不被打上 WorkBuddy 标签。

---

## 8. 结论

### 8.1 直接回答

**官方区分非官方客户端，靠的不是请求签名，而是：**

1. **服务端签发的动态凭证**（Turing token 5 分钟刷新 + Qimei36 设备验签）
2. **登录链路一致性**（accessToken ↔ device nonce ↔ 请求 IP）
3. **行为特征**（请求节奏、并发、模型选择分布）
4. **缺失信号记账**（缺头不立即处置，累积判断）

### 8.2 客户端侧的防御力度

| 维度 | 强度 |
|---|---|
| 代码混淆 | 无（单行压缩，变量名混淆但可读） |
| 密钥保护 | 无（产品配置全明文） |
| 请求签名 | **无** |
| 完整性校验 | 无（扩展包有 Ed25519，但主程序无） |
| 原生依赖 | Medium（Qimei/Turing 两个 DLL） |

### 8.3 真正起作用的只有两个 DLL

整个"客户端身份识别"体系，剥掉所有可伪造的头之后，**只剩下**：

```
qimei.dll          → qimei36（7 天有效）
TuringShieldSDK.dll → device token（5 分钟有效）
```

这两个是唯一的**服务端不可伪造**的信号源。其余全部是"配合性证据"——用于降低误判，而非独立判据。

---

*复核路径：`main/server.js` 偏移 4162583（VlmContextEnvelope）、4170590（VlmProxy.dispatch）、4004135（X-WorkBuddy-User-POI）、1043171（forwardableRequestHeaders）；`cli/dist/codebuddy-lite-wb.mjs` 偏移 11211853（ENV_CLIENT_INFO_KEYS）、11217122（UserAgentHttpInterceptor）、4083353（machineId）、4754082（本地网关 HMAC）、11057163（请求头常量）；`cli/product.json`（qimei36AppKey / turingSdk.channelId）。*
