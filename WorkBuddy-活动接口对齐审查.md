# 活动 / 签到 / 邀请接口对齐审查（续）

> 对象：`core/wb_cn/growth.go`（15 个路径）+ `checkin.go`
> 基准：WorkBuddy 5.12.3 `main/account.js`、`main/server.js`、`main/connector-harness-marketplace.js`
> 上一轮已修：签到路径与字段、积分三路 —— 本轮专查活动域
> 结论：**插件自建了一整套 growth 接口，与官方完全不是同一套**

---

## 0. 结论摘要

| 类别 | 插件 | 官方 | 判定 |
|---|---|---|---|
| 增长任务 | `/v2/activity/growth/tasks` | 无此路径 | ❌ 插件自造 |
| 行驶/旅行动作 | `/activity/growth/buddy/travel/{status,depart,claim}` | 只有 `claim`，且服务端无 `status`/`depart` | ⚠️ 部分对 |
| 抽奖 | `/activity/growth/lottery/*` | **完全不存在** | ❌ 插件自造 |
| 能量/热力图 | `/activity/growth/{energy,heatmap}` | **完全不存在** | ❌ 插件自造 |
| 兑换/连签 | `/activity/growth/{redeem,streak}` | **完全不存在** | ❌ 插件自造 |
| Buddy 额度/开启 | `/activity/growth/buddy/{quota,open}` | 只有 `info` | ⚠️ 部分对 |
| **活动 banner** | 无 | `/v2/activity/workbuddy/banner` | ❌ 缺失 |
| **邀请码** | 无 | `/activity/workbuddy/invitation/v2/my-code` | ❌ 缺失 |
| **邀请记录** | 无 | `/activity/workbuddy/invitation/v2/invite-records` | ❌ 缺失 |
| **大使状态** | 无 | `/v2/activity/ambassador/status` | ❌ 缺失 |

---

## 1. 插件路径 vs 官方路径（完整对照）

### 1.1 插件 implement 的 15 个路径

```go
// core/wb_cn/growth.go
growthTasksListPath    = "/v2/activity/growth/tasks"
growthTasksAcceptPath  = "/v2/activity/growth/tasks/accept"
growthTravelStatusPath = "/activity/growth/buddy/travel/status"
growthTravelDepartPath = "/activity/growth/buddy/travel/depart"
growthTravelClaimPath  = "/activity/growth/buddy/travel/claim"
growthStreakPath       = "/activity/growth/streak"
growthRedeemPath       = "/activity/growth/redeem"
growthLotterySummary   = "/activity/growth/lottery/summary"
growthLotteryChancesPath = "/activity/growth/lottery/chances"
growthLotteryDrawPath    = "/activity/growth/lottery/draw"
growthBuddyQuotaPath     = "/activity/growth/buddy/quota"
growthBuddyOpenPath      = "/activity/growth/buddy/open"
growthEnergyPath         = "/activity/growth/energy"
growthHeatmapPath        = "/activity/growth/heatmap"
// + 任务领取：/activity/growth/tasks/{code}/claim
```

### 1.2 官方实际使用的路径

```js
// account.js — CloudAccountRepo
GET  /activity/growth/buddy/info                       // 增长 Buddy 状态
POST /activity/growth/buddy/travel/claim               // 领取行驶奖励
GET  /activity/workbuddy/invitation/v2/my-code         // 我的邀请码
GET  /activity/workbuddy/invitation/v2/invite-records  // 邀请记录
GET  /ambassador/status                                // （Cloud 前缀为空，Desktop 为 /v2）
GET  /activity/banner                                  // （同上）

// server.js — GrowthFacade（独立鉴权实现）
GET  {endpoint}/v2/activity/growth/buddy/info

// connector-harness-marketplace.js — Desktop 实现
GET  {endpoint}/v2/activity/ambassador/status
GET  {endpoint}/v2/activity/workbuddy/banner

// server.js — Notifications/Activity Repo
GET  /v2/activity/banner
POST /activity/growth/buddy/travel/claim
```

### 1.3 交集

**只有 1 个路径是共通的**：

```
/activity/growth/buddy/travel/claim   ✅
```

其余 14 个插件路径在官方客户端**零命中**。

---

## 2. 逐项分析

### 2.1 增长 Buddy

| 项 | 插件 | 官方 |
|---|---|---|
| 查询 | `/activity/growth/buddy/quota` | **`/v2/activity/growth/buddy/info`** |
| 开启 | `/activity/growth/buddy/open` | 不存在 |
| 领取 | `/activity/growth/buddy/travel/claim` | ✅ 一致 |

**官方 `getGrowthBuddy` 完整实现**（`server.js:3416343`）：

```js
async function getGrowthBuddy(e) {
    let n = e.authenticationManager.currentSessionSubject.getValue();
    if (!n?.auth?.accessToken) return null;
    let r = e.productManager.getEndpoint();
    let { account: i, auth: a } = n;
    let o = {
        Accept: "application/json",
        Authorization: `Bearer ${a.accessToken}`,
        "Content-Type": "application/json",
    };
    i?.uid && (o["X-User-Id"] = i.uid);
    i?.enterpriseId && (o["X-Enterprise-Id"] = i.enterpriseId,
                        o["X-Tenant-Id"]    = i.enterpriseId);
    i?.departmentFullName && (o["X-Department-Info"] = i.departmentFullName);
    a.domain && (o["X-Domain"] = a.domain);

    let s = await e.fetch(`${r}/v2/activity/growth/buddy/info`, { headers: o });
    if (!s.ok) return null;
    let c = await s.json();
    return c.code !== 0 || !c.data ? null : c.data;
}
```

**差异**：

1. 路径：`/buddy/quota` → `/buddy/info`
2. 方法：插件用 POST，官方是 **GET**
3. **`X-Department-Info` 头缺失**（部门全名，企业账号需要）

### 2.2 活动 Banner —— 插件完全缺失

官方有三个变体，按产品区分：

```js
// connector-harness-marketplace.js — Desktop 专用（带完整产品头）
GET ${endpoint}/v2/activity/workbuddy/banner
headers: {
    ...this.buildHeaders(e),
    "User-Agent":     `WorkBuddy/${WORKBUDDY_CLIENT_VERSION}`,
    "X-IDE-Type":     "WorkBuddy",
    "X-IDE-Name":     "WorkBuddy",
    "X-IDE-Version":  WORKBUDDY_CLIENT_VERSION,
    "X-Product":      "WorkBuddy",
}

// server.js — 通用
GET /v2/activity/banner
```

**响应结构**（`connector-harness-marketplace.js:434262`）：

```js
return {
    id:             e.activity_id,
    active:         e.activity_online_status && e.status === "None",
    bannerContent:  e.banner_content,
    link:           e.detail_link,
    level:          e.activity_level,
    startTime:      e.start_time,
    endTime:        e.end_time,
    action:         { type, label, url, modelId, fallbackUrl },  // open_url | switch_model
};
```

**`action.type` 只有两种**：`open_url` / `switch_model`。

插件**完全没有实现**，活动运营横幅无法展示。

### 2.3 邀请体系 —— 插件完全缺失

```js
// account.js — inviteCode()
let e = await this.deps.context.http.get(`/activity/workbuddy/invitation/v2/my-code`);
let t = e?.data?.invite_code?.trim();
if (e?.code === 0 && t)
    return { inviteCode: t, expiresAt: e.data?.expires_at ?? "" };

// account.js — inviteRecords()
let e = await this.deps.context.http.get(`/activity/workbuddy/invitation/v2/invite-records`);
if (e?.code === 0 && e.data)
    return {
        friends: (e.data.friends ?? []).map(e => ({
            userId:      e.user_id ?? "",
            userName:    e.user_name ?? "",
            email:       e.email ?? "",
            registeredAt: e.registered_at ?? "",
            activated:   e.activated === true,
            creditsTags: Array.isArray(e.credits_tags)
                ? e.credits_tags.filter(e => Number.isFinite(e)) : [],
        })),
        totalInvited: e.data.total_invited ?? 0,
        totalUsed:    e.data.total_used ?? 0,
        totalCredits: e.data.total_credits ?? 0,
    };
```

**完整的邀请域**：邀请码 + 有效期、好友列表（含激活状态、积分标签）、汇总统计。

插件**一个都没做**。

### 2.4 大使状态 —— 插件缺失

```js
// connector-harness-marketplace.js — Desktop
GET ${endpoint}/v2/activity/ambassador/status
→ { isAmbassador: !!n.data.data.isAmbassador }

// account.js — Cloud（billingPrefix 为空）
GET /ambassador/status
→ { isAmbassador: e.data?.is_ambassador }
```

**注意字段命名差异**：Desktop 用 `isAmbassador`，Cloud 用 `is_ambassador`。

### 2.5 插件自造的接口

以下 8 个路径**官方客户端完全不存在**：

```
/activity/growth/lottery/summary
/activity/growth/lottery/chances
/activity/growth/lottery/draw
/activity/growth/energy
/activity/growth/heatmap
/activity/growth/redeem
/activity/growth/streak
/v2/activity/growth/tasks
/v2/activity/growth/tasks/accept
/activity/growth/tasks/{code}/claim
```

**可能的情况**：

- 这些接口**曾经存在**（旧版本客户端有），插件基于旧版本实现
- 或者是插件作者从**网页版 growth-center** 抓的（注意插件设了 `Origin`/`Referer` 指向 `/profile/growth-center`）

### 2.6 域名与鉴权差异

**插件**（`growth.go:62,105-106`）：

```go
const growthWebBaseCN = "https://www.workbuddy.cn"
h.Set("Origin", growthWebBaseCN)
h.Set("Referer", growthWebBaseCN+"/profile/growth-center")
```

这是**网页端**的特征——浏览器请求才会带 `Origin`/`Referer`。

**官方桌面客户端**：

```js
// connector-harness-marketplace.js
let t = this.productManager.getEndpoint().replace(/\/+$/, "");   // 动态 endpoint
this.http.get(`${t}/v2/activity/workbuddy/banner`, { headers: {...} });
// 无 Origin / Referer
```

**结论**：插件在模拟**网页版**，官方客户端是**原生 API 调用**。两者在服务端看来是不同的客户端类型。

---

## 3. 差异汇总

### P0 — 官方功能插件完全没有

| # | 功能 | 官方路径 |
|---|---|---|
| 1 | 活动横幅 | `GET /v2/activity/workbuddy/banner` |
| 2 | 邀请码 | `GET /activity/workbuddy/invitation/v2/my-code` |
| 3 | 邀请记录 | `GET /activity/workbuddy/invitation/v2/invite-records` |
| 4 | 大使状态 | `GET /v2/activity/ambassador/status` |

### P1 — 插件路径与服务端不符

| # | 插件路径 | 官方路径 | 差异 |
|---|---|---|---|
| 5 | `POST /activity/growth/buddy/quota` | `GET /v2/activity/growth/buddy/info` | 路径+方法都不同 |
| 6 | `/activity/growth/buddy/open` | 无 | 自造 |
| 7 | `/activity/growth/buddy/travel/status` | 无 | 自造 |
| 8 | `/activity/growth/buddy/travel/depart` | 无 | 自造 |

### P2 — 客户端身份不一致

| # | 项 | 插件 | 官方 |
|---|---|---|---|
| 9 | `Origin`/`Referer` | 有（网页特征） | 无 |
| 10 | `X-Department-Info` | 缺失 | 有（企业账号） |
| 11 | 域名 | 硬编码 `www.workbuddy.cn` | 动态 `getEndpoint()` |

### P3 — 孤儿接口（可能已下线）

```
lottery/{summary,chances,draw}
energy, heatmap, redeem, streak
/v2/activity/growth/tasks{,/accept}
```

**建议**：先验证是否还活着，再决定保留或删除。

---

## 4. 建议的动作顺序

### 第一步：验证孤儿接口是否还活着

```bash
# 用有效 token 打一发，看返回
POST https://www.workbuddy.cn/activity/growth/lottery/summary
Authorization: Bearer <token>
X-User-Id: <uid>

# 如果 404 / code!=0 → 已下线，删掉
# 如果 code=0 → 还活着，但官方客户端不用了（可能是 A/B 或旧版兼容）
```

### 第二步：补齐官方四件套

```
GET /v2/activity/workbuddy/banner
GET /activity/workbuddy/invitation/v2/my-code
GET /activity/workbuddy/invitation/v2/invite-records
GET /v2/activity/ambassador/status
```

### 第三步：修正 buddy 查询

```
POST /activity/growth/buddy/quota  →  GET /v2/activity/growth/buddy/info
```

并补 `X-Department-Info` 头。

### 第四步：清理客户端身份

去掉 `Origin`/`Referer`，改用与 chat/billing 一致的 `billingHeaders`。

---

## 5. 一个重要的判断

**这些"自造"接口不一定坏了。**

插件如果有真实用户在用，说明这些路径**服务端可能还保留着**（腾讯很少直接删接口）。但它们已经**不是官方客户端的调用路径**了。

风险在于：

- 如果服务端做了"仅官方客户端可调用"的校验，这些路径可能被逐步下线
- 如果按客户端类型做差异化响应（如给旧客户端降级数据），插件拿到的是旧数据

**建议先跑验证脚本确认存活，再决定是迁移还是保留。**

---

## 6. 待办

需要你确认一件事才能继续：

**插件现在的 growth 功能（抽奖/能量/热力图/兑换/连签/任务）实际能用吗？**

- **能用** → 说明服务端还认这些路径，保留并加官方四件套
- **不能用** → 说明已下线，应该删除并改走官方路径
- **不确定** → 我可以写个探测脚本，用你的账号打一遍所有路径，看哪些返回 code=0

后两条我可以直接做。第一条如果你能直接告诉我（比如面板上抽奖能不能点），能省一轮探测。
