# 积分 / 签到接口对齐审查

> 对象：`core/wb_cn/`（checkin.go、core.go SpecCredits/ParseCredits）
> 基准：WorkBuddy 5.12.3 `main/account.js` 的 `CloudAccountRepo` / `DesktopAccountRepo`
> 结论：**签到基本相符（路径与字段有偏差），积分接口已过时**

---

## 0. 结论摘要

| 域 | 插件实现 | 官方实现 | 判定 |
|---|---|---|---|
| 签到状态探查 | `POST /v2/billing/meter/checkin-activity-status` | `POST /billing/meter/checkin-activity-status`（Desktop 前缀 `/v2` → 同路径） | ✅ 路径一致 |
| 签到动作 | `POST /v2/billing/meter/daily-checkin` | `POST /billing/meter/daily-checkin` | ✅ 路径一致 |
| 签到响应字段 | 12 个 | **22 个** | ⚠️ 缺 10 个 |
| **积分查询** | `POST /v2/billing/meter/get-user-resource` | **`/get-user-resource-summary` + `/get-user-resource-paid-packages` + `/get-user-resource-free-packages`** | ❌ **旧接口，官方已弃用** |
| 企业用户积分 | 插件未实现 | `POST /billing/meter/get-enterprise-user-usage` + `X-Enterprise-Id` 头 | ❌ 缺失 |

---

## 1. 签到接口

### 1.1 路径 —— 一致

官方（`main/account.js:441325`）：

```js
DesktopAccountRepo = class extends CloudAccountRepo {
    get billingPrefix() { return `/v2` }
}
```

调用处：

```js
async checkinStatus() {
    let e = await this.postCheckin(`${this.billingPrefix}/billing/meter/checkin-activity-status`);
    ...
}
async checkin() {
    let e = await this.postCheckin(`${this.billingPrefix}/billing/meter/daily-checkin`);
    ...
}
```

插件（`checkin.go:13-16`）：

```go
checkinActionPath = "/v2/billing/meter/daily-checkin"
checkinStatusPath = "/v2/billing/meter/checkin-activity-status"
```

**完全一致。**

### 1.2 请求 —— 一致

官方：

```js
async postCheckin(e) {
    let t = await this.getCheckinRequestHeaders();   // Desktop 实现返回 undefined
    return t ? this.deps.context.http.post(e, {}, { headers: t })
             : this.deps.context.http.post(e, {});
}
```

`DesktopAccountRepo` 没有覆写 `getCheckinRequestHeaders`，基类返回 `undefined`，所以是 **POST + 空对象 body + 默认头**。

插件：

```go
Method: "POST", URL: billingBase + checkinStatusPath, Headers: h, Body: []byte("{}")
```

**一致**（`{}` 就是空对象）。

### 1.3 响应字段 —— 缺 10 个

官方映射（`account.js:14760`）：

```js
return {
    active:            t.active ?? false,
    todayCheckedIn:    t.today_checked_in ?? false,
    streakDays:        t.streak_days ?? 0,
    dailyCredit:       t.daily_credit ?? 0,
    todayCredit:       t.today_credit ?? 0,
    isStreakDay:       t.is_streak_day ?? false,
    nextStreakDay:     t.next_streak_day ?? 0,
    streakBonusDays:   t.streak_bonus_days,
    streakBonusCredit: t.streak_bonus_credit,
    checkinDates:      t.checkin_dates ?? [],
    totalCredits:      t.total_credits,
    startTime:         t.start_time,
    endTime:           t.end_time,
    themeName:         t.theme_name,
    season:            t.season,
    activityName:      t.activity_name,
    claimButtonText:   t.claim_button_text,
    actionButton:      t.action_button,
}
```

对比插件 `CheckinStatus`（`checkin.go:23-37`）：

| 字段 | 插件 | 官方 | 说明 |
|---|---|---|---|
| `active` | ✅ | ✅ | |
| `today_checked_in` | ✅ | ✅ | |
| `streak_days` | ✅ | ✅ | |
| `daily_credit` | ✅ | ✅ | |
| `today_credit` | ✅ | ✅ | |
| `is_streak_day` | ✅ | ✅ | |
| `checkin_dates` | ✅ | ✅ | |
| `total_credits` | ✅ | ✅ | |
| **`next_streak_day`** | ❌ | ✅ | 下一个连续天数目标 |
| **`streak_bonus_days`** | ❌ | ✅ | 连续奖励所需天数 |
| **`streak_bonus_credit`** | ❌ | ✅ | 连续奖励积分 |
| **`start_time`** | ❌ | ✅ | 活动开始 |
| **`end_time`** | ❌ | ✅ | 活动结束 |
| **`theme_name`** | ❌ | ✅ | 主题皮肤 |
| **`season`** | ❌ | ✅ | 赛季标识 |
| **`activity_name`** | ❌ | ✅ | 活动名 |
| **`claim_button_text`** | ❌ | ✅ | 领取按钮文案 |
| **`action_button`** | ❌ | ✅ | 动作按钮状态 |
| `week_checkin_days` | ⚠️ 插件有 | ❌ 官方无 | **插件自造** |
| `week_progress` | ⚠️ 插件有 | ❌ 官方无 | **插件自造** |

**结论**：核心状态字段齐了，但**活动运营字段全缺**（赛季、主题、按钮文案、连续奖励）。这些是 UI 展示用的，插件如果只做签到动作不影响功能；如果要在面板里展示活动信息就会缺内容。

### 1.4 签到动作响应 —— 缺 2 个字段

官方：

```js
return {
    status: _.Claimed,
    credit:        e?.credit ?? 0,
    streakDays:    e?.streak_days ?? 0,
    isStreakDay:   e?.is_streak_day ?? false,
    // 内部还带 nextStreakDay / streakBonusDays / streakBonusCredit
}
```

完整字段（从 `account.js:15581`）：

```js
{ ..._, credit: e?.credit ?? 0, streakDays: e?.streak_days ?? 0,
  isStreakDay: e?.is_streak_day ?? false,
  nextStreakDay: ..., streakBonusDays: ..., streakBonusCredit: ... }
```

插件目前只解析状态，没有专门的动作响应结构。**建议补 `CheckinResult`**。

### 1.5 错误码映射 —— 插件缺失

官方有 `mapCheckinStatus(code)`：

```js
let e = await this.postCheckin(`${this.billingPrefix}/billing/meter/daily-checkin`);
return e?.code && e.code !== 0
    ? { status: mapCheckinStatus(e.code), message: e.msg ?? "checkin failed" }
    : { status: _.Claimed, ... }
```

插件 `CheckinActionSpec` 只构造请求，没有把返回码映射成状态。**需要看调用方怎么处理**（可能在 feature 层）。

---

## 2. 积分接口 —— 严重过时

### 2.1 官方现在的三路查询

`CloudAccountRepo.billing()`（`account.js:12448`）：

```js
async billing() {
    let e = await this.profile();
    if (!e) return;

    // 企业账号走专用接口
    if (e.enterpriseId) {
        let t = await this.deps.context.http.post(
            `${this.billingPrefix}/billing/meter/get-enterprise-user-usage`,
            {},
            { headers: { "X-Enterprise-Id": e.enterpriseId } }
        );
        if (t?.code !== 0) return;
        let n = t.data, r = n?.limit_num === -1;
        return {
            plan: "enterprise",
            creditsLeft:  r ? -1 : (n?.limit_num ?? 0) - (n?.used_num ?? 0),
            creditsTotal: r ? -1 : n?.limit_num ?? 0,
            unlimited: r,
            expireAt: e.expireAt,
        };
    }

    // 个人账号走 summary
    let t = await this.deps.context.http.post(
        `${this.resourcePrefix}/billing/meter/get-user-resource-summary`, {}
    );
    if (!t?.data) return;
    let n = parseResourceSummary(t.data),
        r = n.packages.map(e => ({
            commodityCode: e.packageCode,
            remaining:     e.cycleRemain,
            total:         e.cycleTotal,
        })),
        i = sumSummaryCapacity(n);
    return {
        plan: e.editionType,
        creditsLeft: i.left, creditsTotal: i.total, unlimited: false,
        expireAt: e.expireAt, resources: r,
    };
}
```

`DesktopAccountRepo` 覆写的版本（`account.js:443976`）加了鉴权判断：

```js
async billing() {
    if (this.ctx.accountProvider?.()?.uid) try {
        let e = await super.profile();
        ...
```

### 2.2 三路资源明细

```js
fetchUserResources({
    skipPaidForFreeUser: !t,
    fetchSummary:       () => this.fetchResourceSummary(r),
    fetchPaidPackages:  e => this.fetchResourcePackagesPage(
        `/billing/meter/get-user-resource-paid-packages`, `paid`, r, e, { NeedRenewInfo: true }),
    fetchFreePackages:  e => this.fetchResourcePackagesPage(
        `/billing/meter/get-user-resource-free-packages`, `free`, r, e, buildSlicePeriodRange()),
})
```

**三个接口并发**，任一失败会降级（`failedSources` 记录），不是全有或全无。

### 2.3 插件现状

```go
// core/wb_cn/core.go
func (Core) SpecCredits(acc *core.Account) (*engine.RequestSpec, error) {
    payload := map[string]any{
        "PageNumber": 1, "PageSize": 100, "ProductCode": "p_tcaca", "Status": []int{0, 3},
    }
    ...
    URL: billingBase + pathBillingUse,   // "/v2/billing/meter/get-user-resource"
}
```

**问题**：

1. **`get-user-resource` 在官方客户端里完全不存在**（全量搜索 0 命中）
2. `ProductCode: "p_tcaca"` 是旧参数，官方现在用 `PackageCodes`
3. `Status: [0, 3]` 与官方一致（`xe = [0,3]` —— valid + usedUp）✅
4. `PageSize: 100` 官方是 `Se = 200`

### 2.4 官方分页参数（`queryCreditPackages`）

```js
let c = {
    PageNumber: r,
    PageSize:   i,                      // min(200, max(1, pageSize))
    ...n,                               // 附加条件
    IsDisplayTotalInfo: true,
};
```

插件缺少 `IsDisplayTotalInfo: true`，这会影响 `TotalCount` 是否返回。

---

## 3. 差异清单

### P0 — 会导致积分查询失败或数据错误

| # | 差异 | 影响 |
|---|---|---|
| 1 | 用 `/get-user-resource`（官方已无此接口） | **积分可能永远查不到** |
| 2 | 缺 `get-user-resource-summary` | 无法拿到套餐总量/周期余量 |
| 3 | 缺 `paid-packages` / `free-packages` | 无法按包明细拆分 |
| 4 | 缺企业分支 `get-enterprise-user-usage` + `X-Enterprise-Id` | **企业账号积分完全无法查询** |

### P1 — 影响准确性

| # | 差异 | 影响 |
|---|---|---|
| 5 | `PageSize: 100` vs 官方 200 | 包多时少拉数据 |
| 6 | 缺 `IsDisplayTotalInfo: true` | `TotalCount` 可能为 0，无法判断 hasMore |
| 7 | `ProductCode` vs `PackageCodes` | 过滤条件不生效 |
| 8 | 缺 `Accept-Language` 头 | 双语环境下可能返回错误语言 |

### P2 — 影响展示完整度

| # | 差异 | 影响 |
|---|---|---|
| 9 | 签到缺 10 个运营字段 | 活动面板显示不全 |
| 10 | 签到动作无结构化结果 | 无法回显"获得 N 积分，连续 M 天" |
| 11 | 缺 `mapCheckinStatus` 错误码映射 | 签到失败原因不明确 |

---

## 4. 建议的改法

### 4.1 积分查询（核心）

新增三个 spec，由上层并发调用：

```go
// SpecCreditsSummary → POST /v2/billing/meter/get-user-resource-summary  {}
// SpecCreditsPaid    → POST /v2/billing/meter/get-user-resource-paid-packages
// SpecCreditsFree    → POST /v2/billing/meter/get-user-resource-free-packages
// SpecCreditsEnterprise → POST /v2/billing/meter/get-enterprise-user-usage  {}
//                          headers: X-Enterprise-Id
```

`paid` / `free` 的 body：

```json
{
  "PageNumber": 1,
  "PageSize": 200,
  "PackageCodes": [...],
  "Status": [0, 3],
  "IsDisplayTotalInfo": true,
  "NeedRenewInfo": true          // 仅 paid
}
```

### 4.2 保持向后兼容

`SpecCredits` 可以保留但改为**优先走新接口，失败回落旧接口**，避免老版本 CPA 直接坏掉。

### 4.3 签到补齐字段

```go
type CheckinStatus struct {
    Active            bool     `json:"active"`
    TodayCheckedIn    bool     `json:"today_checked_in"`
    StreakDays        int      `json:"streak_days"`
    DailyCredit       int      `json:"daily_credit"`
    TodayCredit       int      `json:"today_credit"`
    IsStreakDay       bool     `json:"is_streak_day"`
    NextStreakDay     int      `json:"next_streak_day"`        // 新增
    StreakBonusDays   int      `json:"streak_bonus_days"`      // 新增
    StreakBonusCredit int      `json:"streak_bonus_credit"`    // 新增
    CheckinDates      []string `json:"checkin_dates"`
    TotalCredits      int      `json:"total_credits"`
    StartTime         string   `json:"start_time"`             // 新增
    EndTime           string   `json:"end_time"`               // 新增
    ThemeName         string   `json:"theme_name"`             // 新增
    Season            string   `json:"season"`                 // 新增
    ActivityName      string   `json:"activity_name"`          // 新增
    ClaimButtonText   string   `json:"claim_button_text"`      // 新增
    ActionButton      string   `json:"action_button"`          // 新增（可能是对象）
}
```

移除 `week_checkin_days` / `week_progress`（官方无此字段，是插件臆造）。

---

## 5. 一句话总结

**签到动作的路径对了，但响应解析吃不全；积分查询用的是已经不存在的旧接口。**

最大的风险点是 `get-user-resource` —— 如果服务端已经下线这个路径，插件现在拿到的积分要么是空的，要么是 404 后被静默吞掉。

要不要我直接按 §4 改？改动集中在 `core/wb_cn/core.go` + `checkin.go`，不动其他域。
