# WorkBuddy 国内版 前端 ↔ 官方 API 对接映射报告

> **范围**：仅 `ProviderWBCN`（国内版）。国际版（`workbuddy`）与 CodeArts 不在本报告内。
> **前提**：以现有 `ui/preview/index.html` 渲染结构为准。本期对接范围为**「前端硬编码、后端已有数据」**的部分（§3.3 倒计时、§2 签到表现字段、§3.1 档位奖励）；其余前端缺失内容不新增，后端接口保留供后续扩展。
> **基线**：官方客户端 5.12.3 抓包（2026-12-08，851 全量请求 / 191 成长请求）+ `core/wb_cn/` 源码逐行核对。

## 变更摘要（2026-12-08 本轮）

| 改动 | 文件 | 性质 |
|---|---|---|
| `CheckinStatus.Season` 由 `string` 改 `int` | `core/wb_cn/checkin.go` | **线上 bug 修复**，见 §2.1 |
| `ParseTravelStatus` 兼容信封/裸 data 两种形态 | `core/wb_cn/travel.go` | 接线修复，见 §3.3.1 |
| **后台倒计时状态缓存**（15s tick 驱动，不依赖 UI） | `feature/activity/growth.go`、`autoclaim.go` | 见 §3.4 |
| travel summary 改读后台缓存，冷启动才实时拉 | `feature/activity/growth.go` | 倒计时接线 |
| **`today_consumed` 改走官方账本** | `internal/ledger.go`、`feature/account/account.go` | 见 §1.4 |
| **`checkin.streak` 改为信任服务端** | `internal/checkin.go` | 见 §2.3 |
| **`credits.used` 确认沿用 `Total−Remain`** | `core/wb_cn/credits.go` | 官方同公式，见 §6.1 |
| **`credits.percent` 改官方 `floor` / 进度条 `round`** | `core/core.go` | 见 §6.1 |
| **`checkin.recent` 改本地∪服务端并集** | `internal/checkin.go` | 见 §6.2 |
| **`total_granted` 改用 `grantSource` 枚举** | `core/wb_cn/build.go`、`feature/activity/growth.go` | 见 §6.3 |
| **到期标签改官方 ≤1天/≤3天** | `ui/preview/index.html` | 见 §6.4 |
| **`action_button` 渲染到签到卡** | `ui/preview/index.html` | 见 §6.5 |
| **`letter.text` 游记卡片** | `core/wb_cn/travel.go`、`ui/preview/index.html` | 见 §6.6 |
| `CreditPackage` 补 `cycleStart` / `totalDays` / `grantSource` | `core/core.go` | 数据补全 |
| 签到表现字段透传（12 个） | `internal/checkin.go` | 硬编码 → 服务端数据 |
| `GrowthStreakFull` 补 `tiers[]` 奖励明细 | `core/wb_cn/growth.go` | 档位奖励接线 |
| **heatmap 补 Spec + Parser** | `core/wb_cn/growthapi.go` | 见 §4 |
| **「夜猫子任务」更正为「接取并领取任务」** | `ui/preview/index.html` | 该任务不存在，见 §7.1 |
| **任务可用性 `task_avail` + 按钮置灰** | `feature/activity/growth.go`、`ui/preview/index.html` | 空转不再假成功，见 §7.1 |
| **任务表空状态说明** | `ui/preview/index.html` | 见 §7.1 |
| 新增回归测试 | `core/wb_cn/{credits_checkin,growthapi,credits_official}_test.go`、`feature/activity/{travel_wiring,travel_cache,task_avail}_test.go` | 防回退 |

**验证**：`go build ./...` 通过；`go test ./...` 全绿（14 个有测试的包，0 失败）；前端 `node --check` 通过。

---

## 0. 判定口径

| 标记 | 含义 | 判据 |
|---|---|---|
| **N** Native | 字段值 = 官方响应原字段，原名原类型直传 | 后端不改语义，前端不再加工 |
| **D** Derived | 接口给原料，插件做**无歧义单步换算**（求和/回退/格式化） | 可复算，不会与官方 UI 分歧 |
| **C** Computed | 接口不提供，靠本地历史/本地时钟推断 | 多源拼合、有状态、可能漂移 |
| **X** Hardcoded | 无上游，写死 | — |

---

## 1. 积分域

链路：`infoengine.GetCachedCredits`（TTL 2s）→ `wb_cn.Core.FetchCredits` → `feature/account/account.go:126` → UI `mapAccountItem`（`index.html:5019`）

### 1.1 数据源

| 来源 | 路径 | 角色 |
|---|---|---|
| 汇总 | `POST /billing/meter/get-user-resource-summary` | 主数据（包总量 + 分组） |
| 付费包 | `POST /billing/meter/get-user-resource-paid-packages` | 包明细（`NeedRenewInfo:true`） |
| 免费包 | `POST /billing/meter/get-user-resource-free-packages` | 包明细 |
| 企业版 | `POST /v2/billing/meter/get-enterprise-user-usage` | `EnterpriseID` 非空时优先 |
| 兜底 | `POST /v2/billing/meter/get-user-resource` | 上面全失败才走（`credits.go:107`） |

### 1.2 字段映射

| UI 字段 | 上游原字段 | 级别 | 说明 |
|---|---|---|---|
| `credits.remain` | `Packages[].CycleRemainCapacity` 求和 | **D** | 服务端 `TotalCredits` 已解析进 `ServerTotal` 但 UI 未显示 |
| `credits.size` | `Packages[].CycleTotalCapacity` 求和 | **D** | 已过滤 `CapacityType==4`（切片包） |
| `credits.used` | `Σ(CycleTotal − CycleRemain)` | **D** | **不是**直读 `CycleUsedCapacity` |
| `credits.percent` | `remain/size` 本地算 | **C** | `core/core.go:247` `Finalize()` |
| `credits.updated` | `shared.NowCSTString()` | **C** | 是**插件拉取时刻**，非服务端快照时间 |
| `packages[].name` | `grantReason` → `PackageName` → `PackageCode` → `"积分包"` | **D** | 四级回退 |
| `packages[].remain/used/size` | `packageCreditValues(a)` | **D** | |
| `packages[].days` | `shared.CalendarDaysUntil(CycleEndTime)` | **C** | 本地日历差（CST 零点对齐） |
| `packages[].expired` | `!exp.After(NowCST())` | **C** | 本地时钟判定 |
| `packages[].cycleEnd` | `CycleEndTime` → `DeductionEndTime` → `ExpiredTime` | **D** | 三级回退 |

### 1.3 概览卡片「今日消耗 / 今日到期」

| UI 字段 | 来源 | 级别 | 说明 |
|---|---|---|---|
| 今日消耗 | `internal.TodayConsumedFromAPILedger` → 回退 `TodayConsumedFromLedger` | **N**（改后） | 见 §1.4 |
| 今日到期积分 | UI `todayExpiring()` | **C** | 遍历 packages 取 `days===0 && !expired` 的 `remain` 求和 |
| `credit_history[]` | `internal.CreditHistoryFor` | **C** | 插件自记的余额差分，非官方账本（仅作回退与明细展示） |

### 1.4 `today_consumed` 切官方账本（已实现）

**改动前**：从插件自记的 `credit_history` 里筛 `type=="consume"` 且 `time[:10]==今天` 求和。

漏计场景：
- 上游重试——实际只扣一次，本地可能记两次或漏记
- 同一账号在官方桌面端/网页端消耗——插件看不见
- 插件未运行时产生的消耗——完全丢失
- 服务端自己的舍入（账本行是 `8.16999999`，本地记成 `8.17`）

**改动后**（`internal/ledger.go`）：

```
POST /billing/meter/get-user-request-usage
body: {startTime: 今日 00:00:00, endTime: now, pageNum: N, pageSize: 200}
```

- 逐页走到 `seen >= total` 或空页为止，上限 20 页（防病态响应）
- **TTL 60s**：实测账本传播延迟 60–75s，比这更频繁的轮询拿不到更新的数，只是浪费上游配额
- 失败时**缓存 `failed` 标记 60s**，避免上游抖动时每个 2.5s 轮询都重试一次
- 仅 `ProviderWBCN` 走账本；国际版/CodeArts 无此接口，直接回退本地差分
- 回退路径保留：账本不可用时卡片不会变空

`feature/account/account.go` 新增 `todayConsumedFor()` 做这个两级选择，列表与详情两个视图共用。

---

## 2. 签到域（Buddy 加油站）

链路：`internal.CheckinView` → `wb_cn.Core.CheckinStatusSpec` → `POST /v2/billing/meter/checkin-activity-status`

官方响应实测（2026-12-08）：
```json
{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":true,"streak_days":0,
 "daily_credit":100,"today_credit":100,"is_streak_day":false,"next_streak_day":0,
 "streak_bonus_days":0,"streak_bonus_credit":0,"checkin_dates":null,"week_checkin_days":0,
 "week_progress":[false,false,false,false,false,false,false],"total_credits":0,
 "start_time":"2026-09-30 00:00:00","end_time":"2026-12-31 23:59:59",
 "theme_name":"Buddy加油站","season":10,"activity_name":"Buddy应用",
 "claim_button_text":"立即领取",
 "action_button":{"show":true,"text":"体验Buddy应用","action":"workbuddy://home?openBuddySwitcher=true"}}}
```

### 2.1 线上 bug：`season` 类型不匹配（已修复）

`CheckinStatus.Season` 曾被声明为 `string`，但上游返回的是**数字**。Go 的 `encoding/json` 遇到类型不匹配会**整体返回错误**，不是跳过该字段：

```
json: cannot unmarshal number into Go struct field CheckinStatus.season of type string
```

后果链：
```
ParseCheckinStatus 失败 → CheckinView 返回 nil → 前端 item.checkin 为 undefined
→ mapAccountItem 的 `|| {}` 兜底 → 所有账号静默显示「今日未签到」
```

**没有报错、没有告警，界面看起来正常，但签到状态全错。**

未被发现的原因：测试夹具写的是 `"season":"S3"`（字符串），而真实接口是 `"season":10`（数字）——假数据掩盖了 bug。

修复（`core/wb_cn/checkin.go:57`）：
```go
Season int `json:"season"`   // 原: string
```

回归测试：
- `TestCheckinStatusLivePayload` — 用 2026-12-08 真实响应体逐字段校验
- `TestCheckinStatusParsesFullFieldSet` — 夹具由 `"season":"S3"` 改为 `"season":3`

### 2.2 字段映射

| UI 字段 | 上游原字段 | 级别 | 说明 |
|---|---|---|---|
| `checkin.supported` | — | **X** | 前端硬判 `region==="cn"` |
| `checkin.done` | `today_checked_in` | **N** | |
| `checkin.daily` | `daily_credit` | **N** | |
| `checkin.today` | `today_credit` | **N** | |
| `checkin.streak` | `streak_days` | **N**（改后） | ✅ 改为**信任服务端**，见 §2.3 |
| `checkin.recent[7]` | `week_progress` | **C** | 优先级：本地历史 → `week_progress` → `checkin_dates` 推导 → `weekFromStreak` 兜底 |
| UI 今日圆点 | — | **C** | 前端强制 `recent[6] \|\| done` |
| `checkin.themeName` | `theme_name` | **N** | ✅ 本期新接。卡片标题原为硬编码 `"Buddy 加油站"`，现用服务端 `"Buddy加油站"` |
| `checkin.season` | `season` | **N** | ✅ 本期新接 |
| `checkin.activityName` | `activity_name` | **N** | ✅ 本期新接 |
| `checkin.claimButtonText` | `claim_button_text` | **N** | ✅ 本期新接 |
| `checkin.startTime` / `endTime` | `start_time` / `end_time` | **N** | ✅ 本期新接（活动起止） |
| `checkin.isStreakDay` | `is_streak_day` | **N** | ✅ 本期新接 |
| `checkin.nextStreakDay` | `next_streak_day` | **N** | ✅ 本期新接 |
| `checkin.streakBonusDays` / `Credit` | `streak_bonus_*` | **N** | ✅ 本期新接 |

`action_button`（`{show,text,action}` 对象）已透传到后端 map，**前端暂未渲染**——需要独立按钮位置，不在本期。

> 透传落在 `internal/checkin.go` 的返回 map，缓存与轮询合并逻辑（`index.html` 的 `syncAccountCredits`）同步扩展；轮询省略字段时保留上一轮值，不清空。

### 2.3 `checkin.streak` 改为信任服务端（已实现）

**改动前**：本地历史 ≥2 天就用 `checkinStreak(histSet)` 重算，丢弃服务端 `streak_days`。

问题：本地重算在补签卡、断签、以及服务端自己的连签语义下都会漂移；服务端是唯一知道"什么算一次有效签到"的一方。

**改动后**：

```go
streakOut = st.StreakDays
if streakOut <= 0 && st.TodayCheckedIn && len(histSet) > 0 {
    // 唯一例外：今天已签但服务端报了 0 —— 自相矛盾，视为服务端未计算
    streakOut = checkinStreak(histSet, today)
}
```

只有当服务端返回 `0` **且**今天确实已签到时才回退本地——这是个自相矛盾的组合，说明服务端这次没算出连签（比如活动刚切换）。

`recent_days`（7 个圆点）仍走本地历史，因为实测 `week_progress` 在成功签到后**依然全 false**（服务端不回溯填充），本地集合是唯一能填满这一行的来源。

---

## 3. 成长域

链路：`GET /plugins/growth/tasks` → `buildGrowthResponse`（`feature/activity/growth.go:128`）→ `hydrateGrowthFor`（`index.html:5503`）

**provider 守卫**：`resolveGrowthAccount`（`growth.go:858`）只接受 `ProviderWBCN`，非国区账号直接报 `not a CN account`。

单次刷新上游请求数：**6**（list + streak + lottery + travel + energy + buddy-quota），缓存 TTL 活跃 5s / 空闲 10min。

### 3.1 概览卡片

| UI 卡片 | 官方 API | 原字段 | 级别 | 说明 |
|---|---|---|---|---|
| 当前连续登录 | `GET /activity/growth/streak` | `streak.days` | **N** | |
| 补签卡余额 | 同上 | `makeup_cards.balance` | **N** | |
| 兑换档位 | 同上 | `redemption_status.tier_{7,14,28}d_status` + `tiers[]` 奖励 | **D** | 状态空值回填 `"locked"`；✅ 本期新接 `credit`/`energy`/`days`，显示为 `28d 未解锁（150 积分 + 5 能量）` |
| 成长抽奖次数 | `GET /activity/growth/lottery/chances` → 兜底 `/lottery/summary` | `balance` → `chances` | **D** | 取到 0 再换源 |
| 猫猫旅行状态 | `GET /activity/growth/buddy/travel/status` | `state` / `reward_credit` / `daily_limit_reached` | **N** | 本期扩展至完整 `TravelView`（见 §3.3） |
| 成长能量余额 | `GET /activity/growth/energy` | `balance` | **N** | `total_earned` / `total_consumed` 未用 |
| 可开盲盒次数 | `GET /activity/growth/buddy/quota` | `affordable` | **N** | `cost_per_open` / `balance` / `max_open_count` 已传但未渲染 |
| 今日签到 | `checkin-activity-status` | — | 复用 §2 | |
| 已获取福利积分 | `internal.WelfareGrantedFor(acc)` | 本地累加器 | **C** | 为 0 时回退前端 `welfareCreditFromPackages()` 按包名关键词过滤累加 |

### 3.2 任务表

| UI 列 | 官方 API | 原字段 | 级别 |
|---|---|---|---|
| 任务名 / code | `GET /v2/activity/growth/tasks` | `task_name` / `task_code` | **N** |
| 描述 | 同上 | `description` → `task_desc` | **D** |
| 类型（小程序/自动/接取） | 同上 | `task_type` + `task_code` 前缀 | **C** |
| 进度 | 同上 | `current` / `target` | **N** |
| 奖励 | 同上 | `reward_credit` / `reward_energy` | **N** |
| 状态 | 同上 | `claimed` → `claimable` → `status` | **D** |
| 「桌面」徽标 | — | 正则 `/^(Buddy_App\|Buddy_App_QQ)$/` | **X** |
| 「人工」徽标 | — | `wb_wechat_oa_subscribe_task` / `Expert_Philanthropy` | **X** |
| 待领取计数 | 同上 | 前端 filter | **C** |

### 3.3 猫猫旅行倒计时 —— **本期对接**（前后端一起改）

后端 `core/wb_cn/travel.go` 已有完整状态机（`DeriveTravelView` / `DeriveTravelViewWithOffset`），8 个单测覆盖时钟偏移与 stale poll：

```
remaining = (arrive_at + offset) - nowLocal
offset    = local_now - server_now    // 响应时刻测一次
```

问题在于**中间断了两处**：

1. **后端截断**：`growth.go:148` 把 `travel/status` 反序列化进 `wb_cn.GrowthTravel`，而这个结构体（`growth.go:319`）**只有 4 个字段**，`depart_at` / `arrive_at` / `server_now` / `location` 在 `json.Unmarshal` 阶段就被丢了——不是"算了没传"，是**根本没解析**。`TravelStatus` 和 `GrowthTravel` 是两个不同的类型，前者完整、后者残缺。
2. **前端写死**：`travelSub` 对 `traveling` 状态固定输出 `"预计稍后归来"`（`index.html:2278`）。

#### 3.3.1 后端改动（已实现）

| 文件 | 改动 | 状态 |
|---|---|---|
| `feature/activity/growth.go:144` | 改走 `ParseTravelStatus` + `DeriveTravelView`，summary 补 `remaining_seconds` / `ready_at` / `arrive_at_local` / `location_name` / `can_depart` / `can_claim` / `server_offset_seconds` | ✅ |
| `core/wb_cn/travel.go:102` | `ParseTravelStatus` 兼容**信封**与**裸 data** 两种形态 | ✅ 见下 |
| `core/wb_cn/growth.go:318` | `GrowthTravel` 标注为 Deprecated（只服务状态机自动化路径，不再用于 UI） | ✅ |

**接线时发现的第二处 bug**：`internal.GrowthDo` 先跑 `UnwrapGrowthData` 拆掉 `{code,msg,data}` 信封，但 `ParseTravelStatus` 内部走 `growthData` **期望信封**。两者不兼容，直接接会让解析恒失败、倒计时永远为空。修复后按顶层有无 `state` 判别：

```go
var probe struct{ State json.RawMessage `json:"state"` }
json.Unmarshal(raw, &probe)
if len(probe.State) == 0 {
    return growthData(raw, out, "travel status")   // 信封形态
}
return json.Unmarshal(raw, out)                    // 已拆包的 data
```

这个 bug 由新增的 `TestGrowthTravelCarriesCountdown` 抓到——原计划先接再接测试，结果测试先红后绿。

偏移量在**响应时刻**测一次后透传给前端，前端只做线性递减，不重测——避免本地时钟漂移导致倒计时跳变。

#### 3.3.2 前端改动（已实现）

| 位置 | 改动 | 状态 |
|---|---|---|
| `hydrateGrowthFor` | `travel` 对象补 `locationName` / `remaining` / `readyAt` / `canDepart` / `canClaim` / `syncedAt` | ✅ |
| `travelSubText()` 新增 | 抽出独立函数：`traveling` → `倒计时 HH:MM:SS · HH:MM:SS 返回`；`arrived` → `奖励 +N 积分`；`idle` → 按 `canDepart` 显示 | ✅ |
| `travelRemainingSeconds()` 新增 | 用 `syncedAt` 基准按真实流逝时间递减，轮询间隔多大都不会走慢 | ✅ |
| `travelLabel` | `traveling` 显示 `前往{locationName}`，无目的地名回退 `"旅行中"` | ✅ |
| 1s tick | 只改 `#growthTravelSub` 的 textContent，**不重跑 `renderGrowth()`**（否则整张任务表每秒重建） | ✅ |
| 归零处理 | 本地倒计时到 0 时触发**一次** `hydrateGrowthFor`（30s 节流）拉服务端真实状态，不在本地推断 `arrived` | ✅ |

#### 3.3.3 对接后的字段归属

| UI 字段 | 来源 | 级别 |
|---|---|---|
| 旅行状态文案 | `state` | **N** |
| 目的地名 | `location.name` | **N** |
| 倒计时秒数 | `arrive_at − server_now`（服务端算） | **D** |
| 可领奖时刻 | `arrive_at + offset` 格式化 CST | **D** |
| 今日可出发 | `state==idle && !daily_limit_reached` | **D** |
| 奖励积分 | `reward_credit` | **N** |
| 倒计时逐秒递减 | 前端本地 tick | **C** |

#### 3.3.4 未做（不在本期）

- `letter.text` 游记正文（官方 `travel/status` 返回完整段落，含换行和目的地落款）——需要独立 UI 区域承载，本期不接
- `use_deeplink` 跳转——需要处理 `workbuddy://` 协议，本期不接
- `travel/records` 历史记录——对应 §4 未接清单

### 3.4 后台倒计时状态缓存（已实现）

**问题**：前端 1s tick 只管界面显示。浏览器一关，倒计时就停；无头/后台运行时更是完全没有这个逻辑。旅游状态本应由后端自己推进。

**方案**：把状态所有权收归后端。

```
feature/activity/autoclaim.go — 15s 后台 tick（原本就有，改为无条件刷新状态）
  └→ runTravelAutoTick
       ├─ refreshTravelState()           ← 永远执行：拉 travel/status 写缓存
       └─ runAutoTravel()                ← 仅在 AutoTravel.Enabled 且有权限时执行动作
            └→ 也写缓存（复用同一次响应，不重复请求）

feature/activity/growth.go
  travelStateCache[auth_index] = {TravelView, recordID, at}   ← 唯一写入方是 ticker
  travelSummaryFor()   ← 读缓存；冷/过期(>45s)才实时拉一次
```

**关键设计**：

| 决策 | 理由 |
|---|---|
| 状态刷新与动作执行**解耦** | 原来 `AutoTravel.Enabled=false` 就整个 return，缓存永不更新。现在只有"出发/领奖"受开关控制 |
| `UIFocusAll` 只挡动作，不挡刷新 | 原来整个 ticker 直接 return；现在状态照刷，避免手动批量视图下倒计时冻结 |
| 偏移量在**响应时刻**测一次并存入缓存 | 前端只做线性递减；本地时钟漂移不影响判定 |
| 缓存 45s 过期 | 15s tick 正常情况下 3 轮内必刷新；超过 45s 说明 ticker 停了，此时实时拉更可靠 |
| `recordID` 一并缓存 | `TravelView` 不含它，但领奖路径要用 |
| 缓存上限 64 条 + 1h 清理 | 防止删号/轮换 auth_index 后 map 无限增长 |

**前端 tick 降级为纯展示**：只在两帧之间把剩余秒数往下走，每 30s 归零时触发一次 `hydrateGrowthFor` 兜底。**关掉浏览器，后端依然每 15s 推进状态并自动领取。**

单测：`TestTravelStateCacheRoundTrip` / `TestTravelStateCacheExpires` / `TestTravelStateCacheEmptyKeyIsNoop`。

---

## 4. 后端已实现、前端未接（按冻结要求保留）

以下接口**前端零消费**，但解析器与 Spec 完整，实测返回 200。保留在核心供扩展。

| 接口 | Spec 位置 | Parser | 生产调用 |
|---|---|---|---|
| `POST /billing/meter/get-user-request-usage` | `creditsdetail.go:102` | `ParseUsagePage` | ✅ **本轮已接**（`internal/ledger.go`） |
| `GET /activity/growth/heatmap` | `growthapi.go` `GrowthHeatmapSpec` | `ParseGrowthHeatmap` | ✅ **本轮已补 Spec+Parser** |
| `GET /v2/activity/growth/profile` | `growthapi.go:59` | `ParseGrowthProfile` | **0** |
| `GET /v2/activity/growth/badges` | `growthapi.go:64` | `ParseGrowthBadges` | **0** |
| `GET /v2/activity/growth/buddy/info` | `growthapi.go` | `ParseBuddyInfo` | 0（仅 UI `buddy.ai` 间接用） |
| `GET /activity/growth/buddy/list` | `growthapi.go:69` | `ParseBuddyList` | **0** |
| `GET /activity/growth/buddy/templates` | `growthapi.go:74` | `ParseBuddyTemplates` | **0** |
| `GET /activity/growth/travel/config` | `growthapi.go:79` | `ParseTravelConfig` | **0** |
| `GET /activity/growth/travel/records` | `growthapi.go:84` | `ParseTravelRecords` | **0**（`travel/status` 已接，records 未接） |
| `GET /activity/growth/redeem/summary` | `growthapi.go:89` | `ParseRedeemSummary` | **0** |
| `GET /activity/growth/lottery/prizes` | `growthapi.go:94` | `ParseLotteryPrizes` | **0** |
| `GET /activity/growth/lottery/rewards` | `growthapi.go:99` | `ParseLotteryRewards` | **0** |
| `GET /activity/growth/lottery/draws` | `growthapi.go:104` | `ParseLotteryDraws` | **0** |
| `GET /activity/growth/faq` | `growthapi.go:109` | `ParseGrowthFAQ` | **0** |
| 活动 Banner | `activity.go:117` `ActivityBannerSpec` | 有 | **0** |
| 邀请码 | `activity.go:135` `InviteCodeSpec` | 有 | **0** |
| 大使状态 | `activity.go:153` `AmbassadorStatusSpec` | 有 | **0** |
| 云代理配额/权益/列表/已发放 | `cloudagent.go` 4 个 Spec | 有 | **0** |
| 推荐问句/场景 | `recommend.go` 2 个 Spec | 有 | **0** |

**接口完整性**：本轮之前 heatmap 只有路径常量、无 Spec 无 Parser，是唯一"有常量但调不通"的接口；现已补齐并加测试。其余 17 个接口 Spec/Parser 齐全，只是前端没有渲染位。

---

## 5. 分类汇总（国区）

| 级别 | 数量 | 字段 |
|---|---|---|
| **N** 原生透传 | 30 | `today_checked_in` / `daily_credit` / `today_credit` / `theme_name`† / `season`† / `activity_name`† / `claim_button_text`† / `start_time`† / `end_time`† / `is_streak_day`† / `next_streak_day`† / `streak_bonus_*`† / `action_button`† / `streak.days` / `checkin.streak`‡ / `makeup_cards.balance` / `energy.balance` / `buddy_quota.affordable` / `travel.state` / `location.name`† / `letter.text`† / `reward_credit` / `daily_limit_reached` / 今日消耗‡ / `packages.grantSource`† / `tasks` 的 `task_name`/`task_code`/`current`/`target`/`reward_credit`/`reward_energy` |
| **D** 单步换算 | 13 | `credits.remain` / `size` / `used`§ / `percent`§ / `usedPercent`§ / `packages.name` / `packages.cycleEnd` / `packages.cycleStart`† / `packages.totalDays`† / `tier.status` / `tier.credit`† / `tier.energy`† / `lottery_chances` / travel `remaining_seconds`+`ready_at`† |
| **C** 本地计算 | 6 | `updated` / `packages.days` / `expired` / 今日到期 / `credit_history` / `checkin.recent`¶ |
| **X** 硬编码 | 2 | `checkin.supported` / 「桌面」正则 / 「人工」code 列表 |

† 本轮新接。‡ 本轮从 **C** 升级为 **N**。§ 已按官方源码核对公式（§6.1）。¶ 改为本地∪服务端并集（§6.2）。

> travel 倒计时已从 **C** 移出：目的地名、可领奖时刻、可出发判定改由服务端计算，仅逐秒递减留前端。
> 卡片标题 `"Buddy 加油站"` 不再硬编码，改用服务端 `theme_name`（实际值 `"Buddy加油站"`）。
> **本地计算从 10 项降到 6 项**：`today_consumed`、`checkin.streak`、`total_granted`、`percent` 均已换权威源。
> **`credits.used` 保持不变**：官方源码证实其公式就是 `Total−Remain`，原实现正确（§6.1 记录了一次误判与回退）。

---

## 6. 已知问题

| # | 问题 | 影响 | 状态 |
|---|---|---|---|
| 0 | `CheckinStatus.Season` 类型错误导致整包解析失败 | **所有账号静默显示未签到** | ✅ 已修 |
| 0b | `ParseTravelStatus` 与 `GrowthDo` 信封形态不兼容 | 倒计时恒为空 | ✅ 已修 |
| 1 | `today_consumed` 用本地差分，不用官方账本 | 重试/跨端/离线漏计 | ✅ 已切 `get-user-request-usage`，见 §1.4 |
| 2 | `credits.used` 口径 | 冻结场景与官方不一致 | ✅ **已核实**：官方 `resolveResourceCapacity` 用 `max(0, total-left)`，本插件同公式。见 §6.1 |
| 3 | `checkin.streak` 丢弃服务端 `streak_days` | 补签/断签漂移 | ✅ 已改为信任服务端，见 §2.3 |
| 4 | `checkin.recent` 依赖本地历史 | 新设备/换机后为空白 | ✅ 改为本地∪服务端并集，阈值降到 ≥1 天，见 §6.2 |
| 5 | `total_granted` 本地累加 | 换机归零 | ✅ 改用 `grantSource` 枚举分类，见 §6.3 |
| 6 | `credits.percent` 本地算 | 可能与官方不同 | ✅ **已核实**：`floor(remain/size*100)`，进度条 `round(used/size*100)`，见 §6.1 |
| 7 | `packages.days` 本地日历差 | 时区边界可能差 1 天 | ✅ **已核实**：官方不显示剩余天数，只给 ≤1天/≤3天 标签，已照改，见 §6.4 |
| 8 | travel 倒计时未透传 | 只能显示固定文案 | ✅ 已接，见 §3.3 |
| 8b | 倒计时依赖前端 tick | 关浏览器就停 | ✅ 已改后台 15s tick 驱动，见 §3.4 |
| 9 | heatmap 无 Spec | 无法调用 | ✅ 已补 Spec + Parser + 测试 |
| 10 | `action_button` 无渲染位 | 官方「体验Buddy应用」按钮缺失 | ✅ 已渲染到签到卡，见 §6.5 |
| 11 | `letter.text` 游记正文未接 | 到达后卡片缺失 | ✅ 已展示，见 §6.6 |

**14 项全部处理完毕。**

---

### 6.1 官方源码核实：`credits.used` 与 `percent`

上一轮我判断「改用 `CycleUsedCapacity` 更准」，**这是错的**。查官方打包代码后推翻：

`renderer/assets/common-BLmDe5ma.js`（main/account.js 同源）：
```js
function resolveResourceCapacity(e){
  let t = toCount(e?.CycleCapacitySizePrecise), n = toCount(e?.CycleCapacityRemainPrecise);
  return { total: t, left: n, used: Math.max(0, t - n) };
}
```

`parseResourceSummary` 确实提取了 `CycleUsedCapacity`，但**没有任何渲染路径消费它**。官方公式就是 `Total − Remain`，与插件原实现一致。已回退并加测试锁定。

`renderer/assets/SubscriptionUsagePanel-*.js`：
```js
function calcRemainPercent(e,t){ ... return Math.max(0,Math.min(100,Math.floor(t/e*100))) }
function calcUsedPercent(e,t){   ... return Math.max(0,Math.min(100,Math.round(t/e*100))) }
```
- 文字「剩余{percent}%」→ `floor(remain/size*100)`
- 进度条 → `round(used/size*100)`

原实现是 `四舍五入到 2 位小数`，与官方不同。已改为 `Percent`（floor，剩余）+ `UsedPercent`（round，已用）双字段。

### 6.2 `checkin.recent` 跨设备

服务端 `checkin_dates` 实测恒 `null`、`week_progress` 恒全 `false`（不回溯），没有完整历史可依赖。改动：

- 阈值从「本地历史 ≥2 天」降到 **≥1 天**
- 改为**并集**：本地历史 ∪ 服务端 `checkin_dates` ∪ `today_checked_in`

新装机器本地为空时，只要服务端给了任意一天就能渲染，不再是空白行。

### 6.3 `total_granted` 改用 `grantSource`

`AccountAttributes` 里有结构化枚举，比中文包名匹配可靠：

```json
{"Key":"grantSource","Value":"growth_travel","Type":3}
```

实测取值：`daily_checkin` / `growth_travel` / `growth_task_Sequential_Tasks_2` / `lottery_draw`。

`IsWelfareGrantSource()` 按枚举前缀判定，`CreditPackage.GrantSource` 透传到前端，前端 `welfareCreditFromPackages()` 从「猜中文关键词」改为「读枚举」。包列表为空时才回退本地累加器。

### 6.4 到期标签按官方改

官方**不显示「还剩 N 天」**（`SubscriptionUsagePanel` 里没有 `remainingDays`/`.diff(`）。它显示到期时刻 + 临界标签：

```js
function resolveExpiryLevel(e,t){ let n=e-t; return n<=0?null : n<=864e5?'critical' : n<=2592e5?'warning' : null }
```

即 `≤1天` → critical，`≤3天` → warning，再远不显示。前端 `pkgExpiryBadge()` 已照此实现，替换原来的 `days<=7 临期`。

### 6.5 `action_button` 渲染

`{show,text,action}` 对象已接到签到卡副标题。`action` 是 `workbuddy://` 协议时只显示可悬停文案（浏览器无法唤起客户端），`https://` 时渲染为外链。

### 6.6 `letter.text` 游记

`TravelView.Letter` 携带完整正文（含换行和目的地落款），summary 透传，前端在统计卡下方渲染「Buddy 来信」卡片，`white-space: pre-wrap` 保留上游格式。

---

### 6.7 附带核实：官方不显示的东西

| 项 | 官方行为 | 依据 |
|---|---|---|
| 冻结积分 `CycleFrozenCapacity` | **asar 内 0 命中**，前端从不读取 | 全仓 grep（排除 node_modules） |
| 积分包剩余天数 | 不显示，只有 ≤1天/≤3天 标签 | `SubscriptionUsagePanel` 无 `remainingDays` |
| 7 天签到圆点 | 国内版积分页是远程 iframe，本地无此组件 | `CreditsUsageEmbedPanel` 仅 2300 字节，无字段计算 |

`CycleFrozenCapacity` 仍保留在 `CreditSnapshot.Frozen` 里供对账，但不参与任何计算。

---

## 7. 关于「桌面/人工」硬编码的官方依据

前几轮怀疑「桌面」正则和「人工」code 列表有官方参照可对齐，**核实结论：没有**。

官方客户端 5.12.3 的成长中心是 `/profile/growth-center` 的**远程 iframe 页面**（`renderer/assets/growth-plan-modal-host-*.js`），任务列表、完成状态、桌面/人工判定全部在**服务端渲染**，Electron 包里不存在对应逻辑：

```
grep "growth/tasks"        → 0 命中
grep "Buddy_App"           → 0 命中
grep "Expert_Philanthropy" → 0 命中
grep "wb_wechat_oa_subscribe_task" → 0 命中
```

客户端本地唯一的成长任务逻辑是 Office「默认打开」任务完成上报（`common-*.js`），与插件判断的任务类型无关。

**结论**：这两处硬编码无法从官方反推，只能靠自己的观测积累。当前抓包只见过 3 个 task_code（`RichMeow_Chat` / `wb_finder_follow` / `first_buddy`），样本不足。后续任务出现时按 `task_type` + `jump_url` 协议前缀（`workbuddy://` vs `https://`）辅助判断，而不是继续追加 code 白名单。

---

## 7.1 「夜猫子任务」核实结论（已修）

**核实：不存在这个任务。** 后端全仓 grep `night` / `owl` / `夜猫子` 零命中，抓包里也没有对应 task_code。它只是 `POST /plugins/growth/tasks/run` 的一个**命名错误的按钮**，实际行为是「接取所有未接任务 + 领取所有可领奖励」。

### 为什么老号看起来"没有这个任务"

抓包实测的 3 个任务全部处于终态：

```
RichMeow_Chat      type=single  status=claimed   tag=限定   ← 限定任务，过期后服务端不再下发
wb_finder_follow   type=single  status=accepted             ← 已接取，未完成
first_buddy        type=auto    status=claimed             ← 一次性，领过即永久 claimed
```

`growthAcceptCandidateCodes` 只挑 `accept_status` 为空或 `not_accepted` 的任务 → 老号一个都匹配不上 → 空转。

**更糟的是空转返回成功**：日志显示「完成 +0 积分」，用户以为跑过了。

### 修复（A+B+C）

**A. 文案改为真实语义**
`夜猫子任务` → `接取并领取任务`，tooltip 写明「接取全部未接任务，并领取所有已完成任务的奖励」。

**B. 前置校验，无任务时置灰**

后端 `buildGrowthResponse` 新增 `summary.task_avail`：

```json
{"total":3, "accept":0, "claim":0, "claimed":2, "actionable":0}
```

前端 `syncGrowthBatchButtons` 按真实可用性逐按钮判定：

| 按钮 | 置灰条件 | 提示 |
|---|---|---|
| Buddy 加油站签到 | 非 CN 账号 | — |
| 猫猫旅行 | `state == traveling` | 正在旅行，倒计时 … |
| 连登管家与抽奖 | 无可兑换档位 且 抽奖次数 0 | 暂无可兑换档位，也没有抽奖次数 |
| 开 Buddy 盲盒 | `affordable == 0` | 成长能量不足（每次 N） |
| 接取并领取任务 | `task_avail.actionable == 0` | 当前账号没有可接取或可领取的任务 |

点击处理函数再加一道运行时校验，防止旧渲染残留导致空转。

**C. 空状态说明**

任务表为空时不再渲染空表格（那看起来像加载失败），改为：

> 该账号当前没有成长任务
> 服务端未下发任何任务（已完成 N 项，限定任务可能已过期）。新账号或新活动上线后会自动出现，无需操作。

后端空跑也不再假成功，日志改为「当前账号没有可接取或可领取的任务（成长任务已全部完成或未下发）」。

**测试**：`TestTaskAvailMatureAccountIsZero`（复现真实抓包状态）/ `TestTaskAvailFreshAccountIsActionable` / `TestTaskAvailEmptyList`。

---

## 8. 验证状态

| 项 | 状态 |
|---|---|
| 官方响应体 | **实测**（`.wb-analysis/capture_fl/`，851+191 请求） |
| 代码路径 | **静态核对**（逐文件定位赋值点） |
| 生产调用方 | **grep 全仓核对**（排除 `_test.go`） |
| provider 守卫 | **已确认**（`growth.go:858` 仅 `ProviderWBCN`） |
| 构建 | `go build ./...` **通过** |
| 测试 | `go test ./...` **全绿**（14 个有测试的包，0 失败） |
| 新增回归测试 | `TestCheckinStatusLivePayload` / `TestGrowthTravelCarriesCountdown` / `TestGrowthTierRewardsParsed` / `TestParseGrowthHeatmap` / `TestTravelStateCache*`(3) / `TestFinalizeMirrorsOfficialPercent` / `TestApplySummaryDerivesUsedLikeOfficial` / `TestGrantSourceClassification` / `TestPackageCarriesGrantSourceAndCycle` / `TestPackageFieldsSerialise` **全部通过** |
| 前端语法 | `node --check` **通过** |
| 官方任务类型逻辑 | **已核实不存在**（远程 iframe，见 §7） |
| 官方积分公式 | **已从打包源码核实**（`SubscriptionUsagePanel-*.js` / `common-BLmDe5ma.js`，见 §6.1） |
| 官方冻结积分 | **已核实不存在**（asar 全仓 0 命中，见 §6.7） |
| 后台倒计时 | **逻辑已验证**（单测覆盖缓存读写/过期/空 key）；**未做真实账号联调** |
| 账本切换 | **逻辑已验证**（`UsageDetailSpec`/`ParseUsagePage` 有既有测试）；**未做真实账号对比**（本地差分 vs 账本应一致） |
| 字段级等价性 | **未完成**：`credits.used` 与官方 `sumSummaryCapacity` 未逐行比对（asar 混淆） |
| `UsagePercent` 官方用法 | **未确认**（summary 响应无此字段） |
| heatmap 完整响应 | **截断**（抓包 `_body(b, 3000)`），parser 用构造数据测试 |
| UI 实际渲染 | **未运行**（静态映射 + 语法检查，未起服务验证） |
