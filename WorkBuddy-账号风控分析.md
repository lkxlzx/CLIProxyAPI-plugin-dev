# WorkBuddy Desktop 5.12.3 — 账号风控分析报告

> 对象：`F:\Program Files\WorkBuddy\versions\5.12.3\resources\app.asar`
> 方式：静态审计，未运行客户端、未发起网络请求
> 本文专注**账号维度**的风控：登录安全、设备绑定、登录态维持、限流配额、席位与封禁、多开检测
> 前置报告：`WorkBuddy-客户端通信架构分析报告.md`（网络层）、`WorkBuddy-风控与请求参数深度分析.md`（工具风控）

---

## 0. 结论摘要

WorkBuddy 的账号风控是**服务端主导、客户端配合上报**的架构。客户端侧只做三件事：

1. **上报足够的身份信号**（设备指纹 + 登录轨迹 + device nonce）
2. **正确解析服务端决策**（错误码 → 具体阻断动作）
3. **不绕过、不缓存越权状态**（收到 401/403/风控码立即失效本地会话）

真正的判定规则在服务端，客户端代码里看不到阈值，但**能看到所有判定结果的含义**。

### 核心码表（最重要的发现）

| 码 | 名称 | 含义 | 客户端行为 |
|---|---|---|---|
| `10081` | IP_LIMIT | IP 限流 | 抛 `SignIpLimitError`，**不再重试**，弹 toast |
| `12005` | LicenseSeatLimit | 席位已满 | 抛 `SignLicenseError`，展示服务端 msg |
| `11212` | LicenseExpired | 许可过期 | 同上 |
| `11216` | TrialExpired | 试用到期 | 同上 |
| `11217` | RetryFetchToken | token 未就绪，继续轮询 | 静默 continue |
| `12151` | RetryFetchAccount | 账号信息未就绪，继续轮询 | 静默 continue |

---

## 1. 登录主流程与风控介入点

### 1.1 完整时序

```
[客户端]                          [服务端]                    [浏览器]
   │                                 │                           │
   │─① POST /v2/plugin/auth/state?platform=workbuddy ─►│           │
   │◄──── authUrl + state ───────────│                           │
   │                                 │                           │
   │─② 拼装 authUrl（加风控参数）     │                           │
   │─③ 打开浏览器 ───────────────────┼──────────────────────────►│
   │                                 │                   用户登录  │
   │                                 │◄──── 授权回调 ────────────│
   │                                 │                           │
   │─④ GET /v2/plugin/auth/token?state=X  （每 1s 轮询）────────►│
   │◄──── 11217（未就绪）────────────│                           │
   │◄──── {accessToken,...} ────────│                           │
   │                                 │                           │
   │─⑤ GET /v2/plugin/login/account?state=X（每 1s 轮询）──────►│
   │◄──── 12151（未就绪）────────────│                           │
   │◄──── {uid, enterpriseId,...} ──│                           │
   │                                 │                           │
   │─⑥ GET /v2/plugin/accounts ─────►│                           │
   │◄──── {accounts:[...]} ─────────│                           │
```

### 1.2 超时与轮询参数

```js
SIGN_IN_PENDING_TIMEOUT$1 = 3e5;   // 300 秒 = 5 分钟
SIGN_IN_FETCH_INTERVAL$1  = 1e3;   // 1 秒
SWITCH_ACCOUNT_RETRY_TIMES = 1;    // 切号只重试 1 次
MAX_ACCOUNT_AUTH_RETRIES   = 1;    // 401/403 只重试 1 次
```

> **5 分钟登录窗口**：从打开浏览器到拿到 token，超过 300 秒直接 `TimeoutError`。这个窗口也是服务端 `state` 的有效期约束。

### 1.3 风控介入点① — `auth/state` 阶段就能被拦

`fetchAuthState()` 请求失败时会走 `toSignLicenseError(e)` 检查：

```js
function toSignLicenseError(e) {
  let t = e?.response?.data;
  if (t && typeof t.code === "number" && LICENSE_ERROR_CODES.has(t.code))
    return new SignLicenseError(t.code, t.msg ?? "");
}
```

`LICENSE_ERROR_CODES = new Set([12005, 11212, 11216])`

**含义**：在**还没打开浏览器之前**，服务端就能用这三个码拒绝这次登录尝试。这是最早的风控闸口。

### 1.4 风控介入点② — 切号时的 IP 限流

```js
async switchAccount(e, t, n) {
  let o = SWITCH_ACCOUNT_RETRY_TIMES;  // 1
  for (; o > 0;) {
    o--;
    try { ... } catch (e) {
      if (e?.response?.code === 403) { s = await this.refreshSession(s, n); continue; }
      if (await this.isIpLimitError(e)) throw new SignIpLimitError;   // ← 直接抛出，不重试
      break;
    }
  }
  throw new SignError("Failed to switch account");
}
```

**关键**：`isIpLimitError` 命中后**立即终止重试循环**。IP 限流是硬阻断，不像 403 那样可以通过刷新 token 恢复。

### 1.5 风控介入点③ — IP 限流的识别逻辑

```js
RESPONSE_CODE_IP_LIMIT = 10081;

async isIpLimitError(e) {
  try {
    let t = e?.response?.data;
    return t?.code === RESPONSE_CODE_IP_LIMIT
        || (t = JSON.parse(await this.streamToString(t)), t?.code === RESPONSE_CODE_IP_LIMIT);
  } catch { return false; }
}
```

注意它同时处理两种响应形态：
- 已解析的 JSON（`response.data` 是对象）
- 流式响应（`response.data` 是 Stream，需要先 `streamToString` 再解析）

这说明**服务端 10081 可能以 SSE 流的形式下发**，客户端做了兼容。

---

## 2. 设备绑定机制（核心）

### 2.1 三层设备标识

| 标识 | 生成方 | 生命周期 | 用途 |
|---|---|---|---|
| **`ww_device_nonce`** | 服务端下发 | 持久化到文件 | 登录页设备绑定 |
| **Qimei36** | 腾讯原生 SDK | 7 天缓存 | 设备唯一指纹 |
| **TuringShield token** | T-Sec 原生 SDK | 5 分钟刷新 | 实时风控评分 |

### 2.2 `ww_device_nonce` — 最强的设备绑定信号

这是账号风控里**最值得关注**的字段。它只在 WorkBuddy 平台生效，被塞进登录 URL：

```js
function appendHostLoginJourneyParams(e, t, n) { ... }
globalDeviceNonce && n?.toLowerCase() === "workbuddy"
  && i.searchParams.set("ww_device_nonce", globalDeviceNonce);
```

**持久化路径**：

```js
var ur = "login-device-nonce";

function resolveLoginDeviceNoncePath(e = process.env) {
  let t = e.WORKBUDDY_CONFIG_DIR?.trim();
  return J.join(t || J.join(Ge.homedir(), ".workbuddy"), ur);
}
// → ~/.workbuddy/login-device-nonce

function persistLoginDeviceNonce(e, t = process.env) {
  let n = e?.trim();
  if (!n) return;
  let r = resolveLoginDeviceNoncePath(t);
  q.mkdirSync(J.dirname(r), { recursive: true });
  q.writeFileSync(r, n, "utf-8");
}

function readLoginDeviceNonce(e = process.env) {
  try { return q.readFileSync(resolveLoginDeviceNoncePath(e), "utf-8").trim() || undefined; }
  catch { return; }
}
```

**关键行为**：

```js
try { persistLoginDeviceNonce(a?.deviceNonce); }
catch (e) { r.warn("[Auth] persist login device nonce failed: " + String(e)); }
```

每次登录都会把服务端给的 `deviceNonce` **覆盖写入** `~/.workbuddy/login-device-nonce`。

> **风控含义**：这个文件相当于**设备身份证**。同一个 nonce 反复登录不同账号，服务端就能关联出"同一设备操作多账号"。反之，同一账号在多个不同 nonce 上登录，就是"多设备登录"信号。

### 2.3 登录 URL 的完整风控参数

打开浏览器前，客户端会往 authUrl 上追加一串参数：

```js
async openAuthUrl(e, t) {
  let n = platform;
  let i = new URL(alignAuthUrlToApiOrigin(e.authUrl, ...));

  // ① 启动来源
  let a = process.env.launch_schema;
  if (a && (whitelist.length === 0 || whitelist.includes(a)))
    i.searchParams.append("launch_schema", a);

  // ② 插件版本
  let o = (await this.clientInfoProvider.get()).pluginVersion;
  o && i.searchParams.append("version", o);

  // ③ 登录轨迹追踪
  hasHostLoginObservation() && appendLoginTraceParams(i, t);

  // ④ 登录会话 ID + journey owner + recovery 信息
  appendHostLoginJourneyParams(i, n, t);

  // ⑤ 设备 nonce ← 核心
  globalDeviceNonce && n?.toLowerCase() === "workbuddy"
    && i.searchParams.set("ww_device_nonce", globalDeviceNonce);

  // ⑥ 强登录提示
  appendLoginPageHintParams(i, n);
}
```

完整参数清单：

| 参数 | 来源 | 说明 |
|---|---|---|
| `launch_schema` | `process.env.launch_schema` | 启动来源，需白名单 |
| `version` | `pluginVersion` | 插件版本 |
| `traceparent` / `tracestate` | W3C trace | 链路追踪 |
| `loginSessionId` | `globalLoginSessionId` | **登录会话 ID（UUID）** |
| `login_owner_id` | `journeyOwnerId` | 登录归属会话 |
| `recovery_of_loss_id` | 登录态丢失恢复 | 登录态丢失后的恢复链路 |
| `previous_auth_session_id` | 同上 | 上一个 auth session |
| `ww_device_nonce` | 设备 nonce | **设备绑定** |
| `force_login_type` | 页面提示 | 强制登录方式 |
| `force_login` | 页面提示 | `1` = 强制登录 |

### 2.4 `loginSessionId` 与 `journeyOwnerId`

```js
function appendLoginObservationParams(e, t) {
  let { recovery: n, journeyOwnerId: r, traceparent: i } = loginObservationContext || {};
  if (i) { e.searchParams.set("traceparent", i); e.searchParams.delete("tracestate"); }
  else appendLoginTraceParams(e, t);

  r && e.searchParams.set("login_owner_id", r);

  for (let t of ["recovery_of_loss_id", "previous_auth_session_id"]) {
    let r = n?.[t];
    r && /^[a-z0-9-]{1,128}$/i.test(r) && e.searchParams.set(t, r);
  }
}
```

**`recovery_of_loss_id` 的触发条件**：

```js
let u = s.recovery_of_loss_id
  ? { auth_observation: "login_state", auth_client: "desktop" }
  : {};
```

当检测到**登录态意外丢失**（auth loss）后重新登录，会携带 `recovery_of_loss_id` 和 `previous_auth_session_id`。

> **风控含义**：客户端主动向服务端报告"我是恢复登录，不是因为被封禁"。服务端可据此区分"正常重登"和"异常重登"。

### 2.5 强制登录与踢号

换号弹窗（`LoginOtherAccountModal`）的行为：

```js
r({ forceLogin: true, revokePreviousSession: true })
```

| 参数 | 值 | 效果 |
|---|---|---|
| `forceLogin` | `true` | URL 加 `force_login=1`，服务端强制重新认证 |
| `revokePreviousSession` | `true` | 登录成功后**吊销旧会话** |

吊销实现：

```js
revokeReplacedSession(e, t, n) {
  let r = t?.auth?.refreshToken;
  r && r !== n.auth?.refreshToken && e.removeSession(t, { revokeServerSession: true })
    .catch(e => this.logger.warn("[AuthenticationManager] Revoke replaced session failed: " + e));
}

async removeSession(e, t) {
  if (t?.revokeServerSession !== true) return;
  let n = e?.auth?.refreshToken;
  if (!n) { this.logger.info("[ExternalLinkAuth] Skip server logout: missing refresh token"); return; }
  await this.restOperations.post("/v2/plugin/auth/logout", {}, {
    headers: { "X-Refresh-Token": n, "X-Auth-Refresh-Source": "plugin", "X-No-Authorization": "true" },
  });
}
```

**注意**：`revokePreviousSession` 吊销的是**同设备上旧账号的会话**，不是踢掉其他设备。这是"换号才踢"，不是"登录即踢"。

---

## 3. 登录态维持与失效检测

### 3.1 Token 刷新与风控关系

刷新接口：

```
POST /v2/plugin/auth/token/refresh
X-Refresh-Token: <refresh_token>
X-Auth-Refresh-Source: plugin
```

**401/403 的处理差异**：

```js
async refreshSession(e, t) {
  try { ... }
  catch (e) {
    this.logger.error("refresh token error: " + e);
    if (this.isAuthenticationInvalidError(e)) throw new UnauthorizedError(e);  // 401/403
  }
  throw new SignError("Failed to refresh token");
}
```

`UnauthorizedError` = `AUTH_UNAUTHORIZED`，是**终态**，不会重试。

### 3.2 登录态丢失观测（auth-loss）

WorkBuddy 有一套专门的登录态丢失检测与上报机制：

```js
// 登录里程碑事件（上报到遥测）
milestone("login.start", { ... })
finish("succeeded", succeededIdentity(...))

// 身份信息上报
function succeededIdentity(e) {
  let t = clip(e?.uid, 128);
  if (!t) return {};
  let n = [
    ["user.id", t],
    ["enterprise.id", clip(e?.enterpriseId, 128)],
    ["oneid.account_id", clip(e?.oneidAccountId, 128)],
    ["account.type", clip(e?.type, 64) || "personal"],
  ];
  return Object.fromEntries(n.filter(([, e]) => e));
}
```

### 3.3 登录事件上报结构（完整）

```js
milestone(eventName, {
  login_session_id:        <UUID>,
  login.attempt_id:        <UUID>,
  login.origin_client:     "desktop",
  auth_observation:        "login_state",     // 仅恢复场景
  auth_client:             "desktop",         // 仅恢复场景
  recovery_of_loss_id:     <id>,              // 仅恢复场景
  previous_auth_session_id:<id>,              // 仅恢复场景
  force_login:             "true",            // 强制登录时
  force_login_type:        <type>,            // 指定登录方式时
  duration_ms:             <number>,
  browser_open:            <bool>,
  failed_step:             "authentication" | "token_poll" | "account_poll",
  polls_succeeded:         "token,account",
  error.type:              <AUTH_xxx>,
  error.name:              <Error 类名>,
  "user.id":               <uid>,
  "enterprise.id":         <enterpriseId>,
  "oneid.account_id":      <oneidAccountId>,
  "account.type":          "personal" | "enterprise",
})
```

**事件名清单**：

```
login.start
login.browser_open
login.poll.token
login.poll.account
login.succeeded
login.failed
login.cancelled
```

同时上报为 OTel span（`wb.login.<step>`）和计数器（`wb.login.<step>`），`traceId` 直接用 `loginSessionId` 转 hex：

```js
function toHexTraceId(e) {
  return e.replace(/[^0-9a-fA-F]/g, "").toLowerCase().padEnd(32, "0").slice(0, 32) || "0".repeat(32);
}
```

> **风控含义**：客户端把 `loginSessionId` 同时作为 traceId 上报到遥测，服务端可通过这个 ID 把"客户端日志"和"服务端登录记录"对上。这是完整审计链。

---

## 4. 限流与配额（账号级）

### 4.1 完整的业务错误码枚举

这是本次分析最重要的产出。`cli/dist/codebuddy-lite-wb.mjs` 中：

```js
function (t) {
  // 限流类（6000 段）
  t[t.CraftRateLimit      = 6000] = "CraftRateLimit";
  t[t.CraftRateTPSLimit   = 6001] = "CraftRateTPSLimit";   // 每秒事务数
  t[t.CraftRateTPMLimit   = 6002] = "CraftRateTPMLimit";   // 每分钟 token
  t[t.CraftRateTPHLimit   = 6003] = "CraftRateTPHLimit";   // 每小时 token
  t[t.CraftRateTPDLimit   = 6004] = "CraftRateTPDLimit";   // 每天 token
  t[t.CraftRateRPSLimit   = 6005] = "CraftRateRPSLimit";   // 每秒请求数
  t[t.CraftRateRPMLimit   = 6006] = "CraftRateRPMLimit";   // 每分钟请求数
  t[t.CraftRateRPHLimit   = 6007] = "CraftRateRPHLimit";   // 每小时请求数
  t[t.CraftRateRPDLimit   = 6008] = "CraftRateRPDLimit";   // 每天请求数

  // 用量/配额类（14000 段）
  t[t.UsageLimitExceeded                    = 14001] = "UsageLimitExceeded";
  t[t.ConversationChatTooMany               = 14002] = "ConversationChatTooMany";
  t[t.RateLimitError                        = 14003] = "RateLimitError";
  t[t.UsageLimitExceededEnterprise          = 14012] = "UsageLimitExceededEnterprise";
  t[t.UsageLimitExceededTencent             = 14013] = "UsageLimitExceededTencent";
  t[t.UsageLimitEnterpriseExhausted         = 14014] = "UsageLimitEnterpriseExhausted";
  t[t.UsageLimitLicenseExpired              = 14015] = "UsageLimitLicenseExpired";
  t[t.UsageLimitEnterpriseNotActivated      = 14016] = "UsageLimitEnterpriseNotActivated";
  t[t.UsageLimitUserNotActivated            = 14017] = "UsageLimitUserNotActivated";
  t[t.UsageLimitUserExhausted               = 14018] = "UsageLimitUserExhausted";
  t[t.UsageLimitNoTokenBudget               = 14019] = "UsageLimitNoTokenBudget";
  t[t.UsageLimitExceededDepartment          = 14022] = "UsageLimitExceededDepartment";
  t[t.UsageLimitEnterprisePackageExhausted  = 14023] = "UsageLimitEnterprisePackageExhausted";

  // 其他
  t[t.ConversationLimitExceeded = 10105] = "ConversationLimitExceeded";
  t[t.WebSearchRateLimit        = 15001] = "WebSearchRateLimit";
  t[t.ContextTooLong            = 11115] = "ContextTooLong";
}(Y || (Y = {}));
```

### 4.2 码 → 分类映射（客户端错误归类）

```js
let E = new Map([
  [10105, { category: "quota", subcategory: "quota_active_session" }],
  [15001, { category: "quota", subcategory: "quota_web_search" }],
  [14003, { category: "quota", subcategory: "quota_request_limit" }],
  [14001, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14002, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14012, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14013, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14014, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14018, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14022, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14023, { category: "quota", subcategory: "quota_balance_exhausted" }],
  [14015, { category: "auth",  subcategory: "auth_expired" }],          // 许可过期
  [14016, { category: "quota", subcategory: "quota_not_activated" }],   // 企业未激活
  [14017, { category: "quota", subcategory: "quota_not_activated" }],   // 用户未激活
  [11140, { category: "auth",  subcategory: "auth_forbidden" }],        // 无权访问
  [11141, { category: "model_service", subcategory: "model_behavior_error" }],
  [11142, { category: "auth",  subcategory: "auth_forbidden" }],
]);

// 区间映射
let I = [
  { min: 6000, max: 6004, category: "quota", subcategory: "quota_token_limit" },
  { min: 6005, max: 6008, category: "quota", subcategory: "quota_request_limit" },
];
```

**三组关键分类**：

| 分类 | 子类 | 触发码 |
|---|---|---|
| `quota / quota_balance_exhausted` | 余额耗尽 | 14001, 14002, 14012, 14013, 14014, 14018, 14022, 14023 |
| `quota / quota_token_limit` | Token 速率限制 | 6000-6004 |
| `quota / quota_request_limit` | 请求速率限制 | 6005-6008, 14003 |
| `quota / quota_not_activated` | 未激活 | 14016, 14017 |
| `quota / quota_active_session` | 活跃会话超限 | 10105 |
| `auth / auth_expired` | 许可过期 | 14015 |
| `auth / auth_forbidden` | 无权限 | 11140, 11142 |

### 4.3 重试策略差异

```js
let tR = new Set([Y.RateLimitError]);                    // 14003
let tP = new Set([Y.CraftRateTPSLimit, Y.CraftRateTPMLimit,
                  Y.CraftRateRPSLimit, Y.CraftRateRPMLimit]);   // 6001,6002,6005,6006
let tO = new Set([14001, 14012, 14013, 14014, 14018, 14019, 14022, 14023]);
let tx = new Set([...tR, ...tO]);
```

| 集合 | 含义 | 重试 |
|---|---|---|
| `tP` | 瞬时速率限制（TPS/TPM/RPS/RPM） | **可重试**，等一会儿就好 |
| `tR` / `tO` | 余额耗尽 / 通用限流 | **不可重试**，重试也是同样结果 |

### 4.4 429 / 5xx 重试判定

```js
let tA = new Set([408, 409, 429]);
function isRequestLevelRetryableStatus(t) {
  if (typeof t !== "number" || !Number.isInteger(t)) return false;
  if (tA.has(t)) return true;
  return t >= 500 && t <= 599 && !(t >= 570 && t <= 579);   // 570-579 除外
}
```

`570-579` 区间被**特意排除**——这是腾讯自定义错误区间（业务级错误，不该当网络错误重试）。

### 4.5 服务端限流响应头的解析

```js
let tC = ["anthropic-ratelimit-unified-reset", "x-ratelimit-reset"];

function parseRateLimitResetMs(t, i = Date.now()) {
  for (let n of tC) {
    let c = readHeaderValue(t, n);
    if (c == null) continue;
    let S = String(c).trim();
    if (S === "") continue;
    let E = null;
    if (/^\d+$/.test(S)) E = 1e3 * Number(S);          // Unix 秒
    else { let t = Date.parse(S); Number.isFinite(t) && (E = t); }   // RFC 日期
    if (E == null || !Number.isFinite(E)) continue;
    let I = E - i;
    if (!(I <= 0)) return I;                            // 剩余毫秒
  }
  return null;
}
```

支持 `Retry-After` + 自适应重置头，能精确等到限流窗口结束再重试。

### 4.6 配额耗尽后的 UI 行为

`cli/product.json` 配置了提额入口：

```json
"creditPurchaseActions": {
  "6005": {
    "labelZh": "升级专业版",
    "labelEn": "Upgrade to Pro",
    "url": "https://www.codebuddy.cn/profile/plan",
    "showButton": true
  },
  "14018": {
    "labelZh": "获取 Credits",
    "labelEn": "Get credits",
    "url": "https://www.codebuddy.cn/profile/plan",
    "showButton": true
  }
}
```

- **6005**（RPS 超限）→ 引导升级专业版
- **14018**（用户额度耗尽）→ 引导购买 Credits

---

## 5. 席位与许可（License）

### 5.1 三个许可码

| 码 | 枚举名 | 含义 |
|---|---|---|
| `12005` | `LicenseSeatLimit` | 企业席位已满 |
| `11212` | `LicenseExpired` | 许可过期 |
| `11216` | `TrialExpired` | 试用到期 |

```js
LICENSE_ERROR_CODES = new Set([12005, 11212, 11216]);

function toSignLicenseError(e) {
  let t = e?.response?.data;
  if (t && typeof t.code === "number" && LICENSE_ERROR_CODES.has(t.code))
    return new SignLicenseError(t.code, t.msg ?? "");
}
```

### 5.2 展示方式：直接透传服务端文案

```js
SignLicenseError = class extends CustomError {
  constructor(e, t) { super(t); this.code = e; this.msg = t; }
};
```

UI 层：

```js
case "AUTH_LICENSE":
  return { kind: "toast-raw", type: "error", message: e.detailMessage, fallbackKey: "login.error.unknown" };
```

**`toast-raw` 意味着直接把服务端 `msg` 原文弹出来**。所以：
- 服务端返回什么话，用户就看到什么话
- 席位/试用/过期的具体提示文案完全由服务端控制，客户端不硬编码

### 5.3 席位校验的 `require_seat` 参数

登录 finalize 阶段：

```
GET /signin/finalize?ticket=...&response_type=token&session_state=...&require_seat=true
```

`require_seat=true` 是**强制席位校验**。企业账号无可用席位时，这一步就会被 `12005` 拦下。

### 5.4 企业版判定

```js
ENTERPRISE_EDITIONS = new Set([Edition.Ultimate, Edition.Exclusive]);

function isPersonalEditionAccount(e) {
  if (!e || e.enterpriseId?.trim()) return false;
  let t = e.type?.trim().toLowerCase();
  return !(t && ENTERPRISE_EDITIONS.has(t));
}
```

`ultimate` / `exclusive` 两个版本算企业版。

---

## 6. 多开检测

### 6.1 单实例锁

```js
acquireSingletonLock() {
  let e = electron.app.requestSingleInstanceLock();
  this.startupLog("Phase: single instance lock, gotTheLock=" + e);
  menu_builder.G("A8");
  e || (this.startupLog("SingletonLock failed: another instance running or userData dir inaccessible"),
        this.startupLog("EXITING: SingletonLock not acquired"),
        electron.app.quit(...));
  return e;
}
```

标准 Electron 单例锁，基于 `userData` 目录。

### 6.2 多开是被支持的（官方机制）

但 **userData 目录支持多实例**：

```js
function detectInstanceNumber() {
  if (process.env.WORKBUDDY_FORCE_NO_INSTANCE_NUMBER) return "";
  let e = process.env.WORKBUDDY_INSTANCE_NUMBER?.trim();
  if (e) return e;
  try {
    let e = readAppPathFromEnv();
    if (!e) return "";
    let t = i.resolve(e, "../../../..");
    return i.basename(t).match(/-(\d+)$/)?.[1] ?? "";   // 目录名以 -N 结尾
  } catch { return ""; }
}

function getInstanceSuffix() {
  let e = detectInstanceNumber();
  return e ? "-" + e : "";
}

function deriveDefaultAppName() {
  let e = detectInstanceNumber();
  return e ? c + " [" + e + "]" : c;   // 窗口标题加 [N]
}
```

**判定方式**：安装目录的爷爷目录名如果以 `-2`、`-3` 结尾，就认作第 N 个实例。

配套：

```js
function deriveDefaultSchemes() {
  let e = getInstanceSuffix();
  ...
}
```

不同实例用**不同的 deep link scheme**，避免协议冲突。

> **风控含义**：客户端的单例锁只是防止"同一个 userData 目录跑两个进程"。官方**允许**通过 `-2` 目录后缀开多实例，每个实例独立登录不同账号。这意味着**多开本身不是被禁止的行为**——但多个实例各自带各自的 `ww_device_nonce` 和 Qimei36（同一台机器，指纹相同），服务端可以识别出"同设备多账号"。

### 6.3 多开相关的风控信号汇总

| 信号 | 来源 | 特征 |
|---|---|---|
| 同机多实例 | 目录名 `-N` 后缀 | 不影响指纹，Qimei36 相同 |
| 同设备多账号 | `ww_device_nonce` 相同 | 服务端可关联 |
| 多设备同账号 | 同一 uid 对应多个 nonce | 多设备登录 |
| 进程级隔离 | `WORKBUDDY_INSTANCE_NUMBER` 环境变量 | 可手动指定 |

---

## 7. 账号风控的完整错误码表

### 7.1 客户端 AuthErrorCode（登录态）

```js
AuthErrorCode = {
  OpenExternalLinkFailed: "AUTH_OPEN_EXTERNAL_LINK_FAILED",   // 浏览器打开失败
  Sign:                   "AUTH_SIGN_FAILED",                  // 通用登录失败
  Timeout:                "AUTH_TIMEOUT",                      // 登录超时（300s）
  Canceled:               "AUTH_CANCELED",                     // 用户取消
  IpLimit:                "AUTH_IP_LIMIT",                     // IP 限流 ← 风控
  Unauthorized:           "AUTH_UNAUTHORIZED",                 // 未授权（401/403）
  Network:                "AUTH_NETWORK_ERROR",                // 网络错误
  PermissionDenied:       "AUTH_PERMISSION_DENIED",            // 权限拒绝 ← 风控
  License:                "AUTH_LICENSE",                      // 许可问题 ← 风控
  Unknown:                "AUTH_UNKNOWN",
};
```

### 7.2 错误 → UI 行为映射

```js
function resolveLoginErrorAction(e) {
  let t = e.code;
  if (t === "AUTH_CANCELED") return { kind: "silent", reason: "canceled" };

  switch (t) {
    case "AUTH_OPEN_EXTERNAL_LINK_FAILED":
      return { kind: "toast", type: "error", messageKey: "login.error.openExternalLinkFailed" };
    case "AUTH_NETWORK_ERROR":
    case "AUTH_SIGN_FAILED":
      return { kind: "toast", type: "error", messageKey: "login.error.network", withNetworkDiag: true };
    case "AUTH_TIMEOUT":
      return { kind: "toast", type: "error", messageKey: "login.error.timeout", withNetworkDiag: true };
    case "AUTH_IP_LIMIT":
      return { kind: "toast", type: "error", messageKey: "login.error.ipLimit" };          // ← 无网络诊断
    case "AUTH_UNAUTHORIZED":
      return { kind: "toast", type: "error", messageKey: "login.error.unauthorized" };
    case "AUTH_PERMISSION_DENIED":
      return { kind: "dialog", titleKey: "login.error.permissionDenied.title",
               messageKey: "login.error.permissionDenied" };                               // ← 用对话框
    case "AUTH_LICENSE":
      return { kind: "toast-raw", type: "error", message: e.detailMessage,
               fallbackKey: "login.error.unknown" };                                       // ← 透传服务端文案
    default:
      return { kind: "toast", type: "error", messageKey: "login.error.unknown", withNetworkDiag: true };
  }
}
```

**UI 权重差异**：

| 类型 | UI 形式 | 说明 |
|---|---|---|
| `AUTH_CANCELED` | 静默 | 用户操作，不打扰 |
| `AUTH_IP_LIMIT` | Toast | **无网络诊断按钮**，纯阻断 |
| `AUTH_PERMISSION_DENIED` | **Dialog** | 唯一用对话框的，说明是不可恢复的严重问题 |
| `AUTH_LICENSE` | Toast 原文 | 服务端说什么就显示什么 |

`withNetworkDiag: true` = 显示"检查网络"按钮。IP 限流和权限拒绝**故意不给**这个按钮，因为不是网络问题。

### 7.3 服务端业务码全景

| 区间 | 段 | 含义 | 风控属性 |
|---|---|---|---|
| 6000-6004 | 限流 | Token 速率（TPS/TPM/TPH/TPD） | 可重试 |
| 6005-6008 | 限流 | 请求速率（RPS/RPM/RPH/RPD） | 可重试 |
| 10081 | 账号 | **IP 限流** | 硬阻断 |
| 10105 | 配额 | 活跃会话超限 | 不可重试 |
| 11115 | 请求 | 上下文过长 | 客户端要压缩 |
| 11140 | 权限 | 无权访问 | 硬阻断 |
| 11141 | 模型 | 模型行为错误 | — |
| 11142 | 权限 | 无权访问 | 硬阻断 |
| 11212 | 许可 | **许可过期** | 需续费 |
| 11216 | 许可 | **试用到期** | 需付费 |
| 11217 | 登录 | token 未就绪 | 继续轮询 |
| 12005 | 许可 | **席位已满** | 需扩席 |
| 12151 | 登录 | 账号未就绪 | 继续轮询 |
| 14001 | 配额 | 通用额度耗尽 | 需充值 |
| 14002 | 配额 | 对话次数超限 | 需充值 |
| 14003 | 配额 | 请求限流 | 不可重试 |
| 14012 | 配额 | 企业额度耗尽 | 需充值 |
| 14013 | 配额 | 腾讯额度耗尽 | 需充值 |
| 14014 | 配额 | 企业套餐耗尽 | 需充值 |
| 14015 | 配额 | 许可过期 | 需续费 |
| 14016 | 配额 | 企业未激活 | 需激活 |
| 14017 | 配额 | 用户未激活 | 需激活 |
| 14018 | 配额 | **用户额度耗尽** | 引导买 Credits |
| 14019 | 配额 | 无 Token 预算 | 不可重试 |
| 14022 | 配额 | 部门额度耗尽 | 需充值 |
| 14023 | 配额 | 企业套餐耗尽 | 需充值 |
| 15001 | 配额 | 网络搜索限流 | — |

---

## 8. 风控时间窗与阈值汇总

| 参数 | 值 | 作用 |
|---|---|---|
| `SIGN_IN_PENDING_TIMEOUT` | **300s** | 整个登录流程窗口 |
| `SIGN_IN_FETCH_INTERVAL` | **1s** | 登录轮询间隔 |
| `SWITCH_ACCOUNT_RETRY_TIMES` | **1** | 切号重试次数 |
| `MAX_ACCOUNT_AUTH_RETRIES` | **1** | 401/403 重试次数 |
| `10081` 检测 | 即时 | 命中立即终止，无重试 |
| `login-device-nonce` | 持久化 | 每次登录覆盖 |
| Qimei36 缓存 | **7 天** | `6048e5` |
| Turing token | **5 分钟** | `3e5` |
| 重试排除区间 | **570-579** | 业务错误不当网络错误 |
| 瞬时限流集合 | 6001,6002,6005,6006 | 唯一可重试的业务限流 |

---

## 9. 客户端在账号风控中的实际职责边界

### 9.1 客户端能做的（已实现）

| 能力 | 实现程度 |
|---|---|
| 上报设备指纹（Qimei36 + Turing + device nonce） | 完整 |
| 上报登录轨迹（loginSessionId/journeyOwnerId/traceparent） | 完整 |
| 上报登录态丢失恢复链路 | 完整 |
| 正确解析风控码并阻断 | 完整 |
| 不重试硬阻断（IP 限流/许可/权限） | 完整 |
| 吊销被替换的旧会话 | 完整 |
| 配额耗尽引导付费 | 完整 |

### 9.2 客户端不做的（服务端决策）

| 决策 | 归属 |
|---|---|
| IP 限流阈值（多少次/多长时间） | 服务端 |
| 席位数量 | 服务端 |
| 试用期长度 | 服务端 |
| 额度计算 | 服务端 |
| 账号封禁判定 | 服务端 |
| 设备黑名单 | 服务端 |
| 多开容忍度 | 服务端 |

### 9.3 关键设计观察

**① 硬阻断 vs 软阻断**

```
硬阻断（不重试，直接报错）: 10081 IP限流, 12005/11212/11216 许可, 11140/11142 权限, 14015/14016/14017 激活
软阻断（可重试）:            6001/6002/6005/6006 瞬时限流
继续等待：                    11217/12151 未就绪
```

**② `ww_device_nonce` 是持久的设备身份**

它不是一次性的。写入 `~/.workbuddy/login-device-nonce` 后一直生效，直到下次登录被服务端刷新。这意味着：
- 同一台机器、同一安装，nonce 基本不变
- 想换设备身份，必须让服务端重新下发
- 删除这个文件 = 丢失设备绑定上下文

**③ 许可错误透传服务端文案**

`toast-raw` 的设计说明：席位/试用/过期的具体话术由服务端运营控制，客户端不做硬编码翻译。这意味着**用词会随运营策略变化**。

**④ IP 限流可能是流式响应**

`isIpLimitError` 同时处理 JSON 和 Stream 两种形态，说明 10081 可能在 SSE 流里下发。

**⑤ 多开是官方支持的**

`-2` 目录后缀 + `WORKBUDDY_INSTANCE_NUMBER` 环境变量。客户端不做多开检测，只做单 userData 目录的进程互斥。

---

## 10. 与账号风控相关的本地文件

| 文件 | 路径 | 内容 | 风控作用 |
|---|---|---|---|
| `login-device-nonce` | `~/.workbuddy/` | 设备 nonce 明文 | **设备绑定核心** |
| `qimei-cache.json` | `~/.workbuddy/` | `{qimei36, detectedAt}` | 设备指纹缓存 |
| `device-id` | `~/.workbuddy/` | 设备 ID | 受保护，不可写 |
| `device-id.machine` | `~/.workbuddy/` | 机器级 ID | 受保护，不可写 |
| `.policy-cache.json` | `~/.workbuddy/` | 托管策略缓存 | 企业策略 |
| `activation.record` | 安装目录 | `WB-ACTIVATION-1 / 1 / healthy / 5.12.3 / - / 0` | 安装激活状态 |

---

*复核路径：`main/common2.js`（登录流程、IP 限流、许可码、认证错误码）；`main/server.js` 偏移 151541 起（login-device-nonce、登录观测上报）；`cli/dist/codebuddy-lite-wb.mjs` 偏移 9112574（业务错误码枚举）、8986176（登录轮询码枚举）；`main/workbuddy-paths.js`（实例号检测）；`main/app-instance.js`（单例锁）；`renderer/assets/login-error-toast-DqtejJSj.js`（错误→UI 映射）。*
