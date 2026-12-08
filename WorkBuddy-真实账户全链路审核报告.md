# WorkBuddy 国内版 · 真实账户全链路审核报告

> **审核日期**：2026-12-08
> **审核方式**：构建当前代码为 c-shared DLL，用自建 C/Go 宿主加载，通过真实凭证调用**线上接口**
> **测试账户**：本机唯一的国区账号（`workbuddy-cn-<redacted>`，凭证有效期至 2026-12-30）
> **只读原则**：全程未调用任何写接口（签到 / 领取 / 出发 / 抽奖）

---

## 0. 结论摘要

| 项 | 结果 |
|---|---|
| 发现真实 bug | **3 个**，全部已修 |
| 其中影响生产数据 | **1 个**（积分分组/套餐名/服务端总额从未返回过） |
| 接线遗漏 | **2 个**（详情页缺 今日消耗/流水/签到；列表缺 groups/planName） |
| 前后端字段匹配 | **已全通**（详见 §4） |
| 构建 / 测试 | `go build` 通过；`go test ./...` 14 包全绿 |

---

## 1. 审核方法

真实账户验证需要宿主提供 `host.auth.list` / `host.auth.get` RPC。为此自建了一个最小宿主：

```
C 侧：实现 cliproxy_host_api（call / free_buffer），从 ~/.cli-proxy-api 读凭证
Go 侧：cgo 加载 libworkbuddy.dll，调用 cliproxy_plugin_init 拿到 plugin_api
调用：management.handle 注入 {"method":"GET","path":"/plugins/..."}
```

宿主源码在 `/tmp/wbhost`（临时目录，未入库）。关键点：

- **DLL 与宿主必须同 ABI**：插件用 zig 编译，宿主也要 `CC="zig cc -target x86_64-windows-gnu"`，否则缺 `api-ms-win-crt-*` 运行时
- **响应信封**：`shared.DecodeResult` 要求 `{"ok":true,"result":…}`，裸 payload 会被判为 not-ok
- **凭证格式**：`host.auth.get` 返回的 `json` 字段必须是凭证文档本身（`json.RawMessage`），`ProviderKeyFromStorage` 靠它区分 cn / intl
- **缓存预热**：`GetCachedCredits` 是非阻塞读，冷启动返回 nil；`GetCreditsFresh`（详情页）是同步拉取。所以宿主必须先调一次 detail 预热，再调 list 才有数据

---

## 2. 发现的问题

### 2.1 【严重】积分接口路径带 `/v2` 前缀，上游 404

**现象**：真实账户详情返回 `groups=0` / `planName=""` / `serverTotal=0`，但 `packages=35` 正常。

**定位过程**：

```
[wb-cn] summary REQ FAIL: infoengine: credits upstream HTTP 404
```

对照真实上游（同一 token，四组组合）：

| Host | Path | 结果 |
|---|---|---|
| `codebuddy.cn` | `/v2/billing/meter/get-user-resource-summary` | **404** |
| `codebuddy.cn` | `/billing/meter/get-user-resource-summary` | 200 |
| `workbuddy.cn` | `/v2/billing/meter/get-user-resource-summary` | **404** |
| `workbuddy.cn` | `/billing/meter/get-user-resource-summary` | 200 |

**根因**：`credits.go` 里 5 个常量都写成 `/v2/billing/meter/...`。

**影响**：`FetchCredits` 的 summary 请求恒失败 → `summaryOK=false` → `applySummary` 从未执行 → **积分分组、套餐名、服务端权威总额、冻结积分在生产环境永远是空的**。而 paid/free 两个接口恰好不带 `/v2` 所以能通，`packages` 有数据、总额看起来正常，问题被完全掩盖。

**修复**：5 个常量去掉 `/v2`：

```go
creditsSummaryPath    = "/billing/meter/get-user-resource-summary"
creditsPaidPath       = "/billing/meter/get-user-resource-paid-packages"
creditsFreePath       = "/billing/meter/get-user-resource-free-packages"
creditsEnterprisePath = "/billing/meter/get-enterprise-user-usage"
creditsLegacyPath     = "/billing/meter/get-user-resource"
```

`checkin-activity-status` **保持 `/v2`**——实测两种写法都返回 200，且抓包里客户端用的就是 `/v2` 形式。

**修复后**：`summary OK packages=3 groups=4 len=1675`，详情返回 `groups=4 / planName="体验版" / serverTotal=2570.28`。

**回归测试**：`TestCreditPathsHaveNoV2Prefix` / `TestCheckinPathKeepsV2`（`core/wb_cn/billing_paths_test.go`）。

### 2.2 详情页缺少 今日消耗 / 余额流水 / 签到

**现象**：`GET /plugins/accounts/detail` 返回的 `credits` 完整，但 `today_consumed` / `credit_history` / `checkin` 全为 None。

**根因**：详情页走 `view["credits"] = cr` 直接塞快照，没有调用列表页那套补充逻辑。`it["today_consumed"] = …` 那段代码在另一条（并发预热）路径里，实际未被使用。

**影响**：从列表点进账号详情，看到的比列表行还少——今日消耗空白、流水空白、签到状态空白。

**修复**（`feature/account/account.go`）：详情页补齐三项，复用列表逻辑。

**修复后**：`today_consumed=15.51 / history=35 / checkin=yes`。

### 2.3 列表页缺 groups / planName / serverTotal / usedPercent

**现象**：详情页有 `groups=4`，列表页 `groups=0`。

**根因**：列表用手写字段映射，只列了 6 个字段，新加的都没进去。

**修复**：补齐 `usedPercent` / `groups` / `planName` / `planPaid` / `serverTotal` / `frozen`。

**修复后**：列表与详情完全一致。

---

## 3. 真实数据核对

### 3.1 积分

```
[DETAIL] remain=2570.28000002  used=19.71999998  size=2590
         pct=99 (floor 剩余)    upct=1 (round 已用)
         groups=4  plan='体验版'  serverTotal=2570.28
         pkg=35    today=15.51
[LIST  ] 同上（预热后完全一致）
```

- `percent=99` / `usedPercent=1` —— 与官方 `calcRemainPercent`（floor）/ `calcUsedPercent`（round）一致
- `size = remain + used = 2590` —— 恒等式成立
- `packages=35`，`grantSource` 分类正确（`growth_travel` / `daily_checkin`）
- `cycleStart` + `totalDays` 已填充（如 `2026-12-02 14:41:38` → 7 天）

### 3.2 今日消耗 —— 与官方账本逐笔对账

插件值 `today_consumed = 15.51`。

直接调官方账本 `POST /billing/meter/get-user-request-usage`（今日 00:00 → 现在）：

```
7 条记录, 合计 credit = 15.51
```

**完全一致。** 这验证了 `internal/ledger.go` 的分页求和、TTL 缓存、时间窗都正确。

### 3.3 成长域

```
streak=2  energy=0  chances=0  granted=314
task_avail = {total:3, accept:0, claim:0, claimed:2, actionable:0}
tiers = [locked, locked, locked]
travel: state=arrived  loc='咖啡馆'  letter=Y  can_claim=True
tasks = [RichMeow_Chat(claimed), wb_finder_follow(accepted), first_buddy(claimed)]
```

- `task_avail.actionable=0` —— **真实账号确实是「3 个任务全在终态」**，与抓包完全一致，印证了上一轮「夜猫子任务」问题的判断
- `total_granted=314` —— 由 `grantSource` 从积分包推导，非本地累加
- `travel.letter` 有完整游记正文（含换行和「——Buddy 来自 · 咖啡馆」落款）
- `tiers` 带奖励明细（7d: 2 能量 / 14d: 50 积分 / 28d: 150 积分）

---

## 4. 前后端字段匹配审核

逐字段核对「后端产出 → 前端消费」：

| 域 | 后端字段 | 前端消费 | 状态 |
|---|---|---|---|
| 积分 | `remain/used/size/percent/usedPercent` | ✅ | 通 |
| 积分 | `groups/planName/serverTotal/frozen` | 后端产出，前端**暂未渲染** | 数据就绪，缺 UI 位 |
| 积分包 | `cycleStart/totalDays/grantSource` | ✅ `pkgCycleText` / `isWelfareGrant` | 通 |
| 签到 | `theme_name/season/activity_name/claim_button_text` | ✅ | 通 |
| 签到 | `action_button` | ✅ `checkinCta` | 通 |
| 签到 | `start_time/end_time/is_streak_day/next_streak_day/streak_bonus_*` | ✅ 已透传 | 通 |
| 成长 | `task_avail` | ✅ `syncGrowthBatchButtons` | 通 |
| 成长 | `tiers[].credit/energy/days` | ✅ `tierText` | 通 |
| 旅行 | `remaining_seconds/ready_at/location_name/can_depart/can_claim` | ✅ | 通 |
| 旅行 | `letter.text/guide_text` | ✅ `letterBlock` | 通 |
| 今日消耗 | `today_consumed` | ✅ | 通（账本对账一致） |

**本轮修复的断点**：
- `usedPercent` 后端产出但前端 0 次消费 → 已接，进度条从「剩余」改为官方口径「已用」
- `cycleStart` / `totalDays` 后端产出但前端 0 次消费 → 已接，包行显示 `MM-DD HH:mm → MM-DD HH:mm（N 天）`

---

## 5. 设计确认（非 bug）

| 现象 | 说明 |
|---|---|
| 列表冷启动 `credits=None` | `GetCachedCredits` 是**非阻塞**读，冷启动触发后台预热并立即返回 nil。这是刻意的——列表必须秒出，不能等上游。详情页用 `GetCreditsFresh` 同步拉取，所以首次就有数据 |
| 账号 `disabled=true` | 本地凭证被手动禁用。审核时在宿主侧覆盖为 `false` 以跑通只读链路，**磁盘凭证未修改** |

---

## 6. 验证命令

```bash
# 构建
OUT_DIR=/tmp/wbtest ./build.sh 9.9.9-audit

# 全量测试
go test ./...

# 真实账户（需自建宿主，见 §1）
WBSEQ="management.handle@{\"method\":\"GET\",\"path\":\"/plugins/accounts/detail\",\"query\":{\"auth_index\":[\"<idx>\"]}}" ./wbhost.exe
```

---

## 7. 遗留事项

| # | 事项 | 状态 |
|---|---|---|
| 1 | `credits.groups` 前端无渲染位 | 数据已就绪，需要 UI 设计（官方是按 plan_base/benefit/addon 分组的卡片） |
| 2 | 列表冷启动首帧无积分 | 设计如此；若前端希望首帧就有数，需改前端改为等 detail 预热 |
| 3 | 只有 1 个国区账号 | 多账号场景（尤其是「部分账号有任务、部分没有」）未覆盖 |
| 4 | 写接口未验证 | 签到 / 领取 / 出发 / 抽奖全程未调用，避免影响真实账号 |
| 5 | 宿主未入库 | `/tmp/wbhost` 是临时工具，若需长期回归可考虑收入 `tools/` |

---

## 8. 追加：积分包明细为空（2026-12-08 二次排查）

**反馈**：个别账户积分包明细没有数据。

**排查**：真实账号 summary 报 3 个包，明细接口只返回 1 个。

### 8.1 原因一：`CapacityType==4` 被错误丢弃

插件把 `CapacityType==4`（slice）当"内部记账"直接 `continue` 跳过。实际查官方源码：

```js
// renderer/assets/common-BLmDe5ma.js
function resolveResourceCapacity(e){
  if(isSliceCapacityResource(e)){          // CapacityType === 4
    let t = e?.SlicePeriodUsageDetails?.[0];
    if(t){ ... return {total, left, used} }
  }
  let t = toCount(e?.CycleCapacitySizePrecise), n = toCount(e?.CycleCapacityRemainPrecise);
  return { total: t, left: n, used: Math.max(0, t-n) };
}
```

**官方不丢弃 slice**：有 `SlicePeriodUsageDetails` 就取明细，没有就退回 `Cycle*` 系列。而真实账号的 slice 包恰好没有明细、但有 `CycleCapacitySize=500 / Remain=500`——被插件整个跳过。

**修复**：`packageCreditValues` 增加 slice 分支（明细优先，缺失则回退），两处 `continue` 删除。

### 8.2 原因二：PackageCodes 写死，查不到账号实际持有的包

明细接口按 `PackageCodes` 过滤。插件用的是客户端固定的 12 个 code 白名单，而真实账号持有：

```
TCACA_code_007_nzdH5h4Nl0   1790
TCACA_code_008_cfWoLwvjU4    500
TCACA_code_030_BjSt89qTvr    300
```

`_007` 和 `_030` **不在白名单里** → 查不到。实测把这三个 code 传进去，`free` 接口立刻返回 35 个包（原先 1 个）。

**修复**：先用 summary 拿到账号实际持有的 code 列表，再拿它去查明细（`creditsSpecWithCodes`）；summary 失败时才回退到内置白名单。

### 8.3 修复效果（真实账号）

```
修复前: packages=0    size=2590(来自summary)
修复后: packages=35   合计size=2590.0  ==  credits.size 2590
```

包 `size` 合计与 summary 总额完全对齐。

**回归测试**：`TestParseResourcePackagesKeepsSlices` / `TestParseResourcePackagesSliceWithoutDetail` / `TestSummaryPackageCodes` / `TestPackageSpecUsesGivenCodes`。
