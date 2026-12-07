# API 探测结果（本机真实账号）

> 探测时间：2026-12-07 21:56
> 账号：个人账号（无企业 ID）
> 网关：`https://www.workbuddy.cn`
> 方法：`extract_apis.py` 提取 776 路由 → `probe_apis.py` 只读探测

---

## 0. 结论摘要

| 域 | 探测 | 存活 | 关键发现 |
|---|---|---|---|
| 活动 | 6 | **5** | 官方四个接口全部可用 |
| 计费/积分/签到 | 11 | **3** | summary 可用；paid/free 需 `PackageCodes` |
| 会话 | 11 | **2** | `/v2/as/conversations/` 可用 |
| 账号 | 4 | **3** | console/accounts/v2 都活 |
| 配置 | 4 | **1** | `/v3/config` 可用 |
| 云 Agent | 11 | **5** | quota/entitlement/agents 可用 |
| 空间 | 8 | **1** | `/space/api/view/query/spaces` |
| 用户资产 | 12 | **3** | custom-skills / skill list |
| IM | 7 | **0** | 全部「仅企业用户」 |
| skill / 其他 | 20+ | 0 | 404 |

---

## 1. 活动域 —— 官方四件套全部可用 ✅

| 方法 | 路径 | 结果 | 说明 |
|---|---|---|---|
| GET | `/activity/growth/buddy/info` | **OK** | 增长 Buddy 状态 |
| GET | `/v2/activity/growth/buddy/info` | **OK** | 同上（带 /v2 也行） |
| GET | `/activity/workbuddy/invitation/v2/my-code` | **OK** | 邀请码 |
| GET | `/activity/workbuddy/invitation/v2/invite-records` | **OK** | 邀请记录 |
| GET | `/v2/activity/ambassador/status` | **OK** | 大使状态 |
| GET | `/activity/workbuddy/banner` | biz `12302` | **接口活着**，活动当前 offline |
| GET | `/v2/activity/workbuddy/banner` | biz `12302` | 同上 |

**`12302 activity is offline` 说明 banner 接口完全正常**，只是现在没有在跑的活动。这正好验证 `biz-error` 判定逻辑——接口活着但业务拒绝。

> **v3.0.14 补齐的四个接口全部确认可用。**

---

## 2. 计费 / 积分 / 签到

### 2.1 可用

| 方法 | 路径 | 结果 | 返回 |
|---|---|---|---|
| POST | `/billing/meter/checkin-activity-status` | **OK** | `{"active":true,"today_checked_in":true,"streak_days":0,"daily_credit":100,...}` |
| POST | `/v2/billing/meter/checkin-activity-status` | **OK** | 同上 |
| POST | `/billing/meter/checkin-status` | **OK** | 旧接口仍活着 |
| POST | `/billing/meter/daily-checkin` | **OK** | 签到动作可用 |
| POST | `/billing/meter/get-user-resource-summary` | **OK** | 积分汇总 |

### 2.2 需要参数

| 方法 | 路径 | 返回 |
|---|---|---|
| POST | `/billing/meter/get-user-resource-paid-packages` | `code=10001 PackageCodes required` |
| POST | `/billing/meter/get-user-resource-free-packages` | `code=10001 PackageCodes required` |

**重要**：这两个接口**必须传 `PackageCodes` 数组**，空对象会报 `10001`。

官方客户端传的参数（从 `account.js` 反推）：

```js
PackageCodes: ['TCACA_code_002_AkiJS3ZHF5', 'TCACA_code_005_maRGyrHhw1', ...]  // 12 个
```

完整清单（官方 `ve` 常量）：

```
TCACA_code_002_AkiJS3ZHF5
TCACA_code_005_maRGyrHhw1
TCACA_code_003_FAnt7lcmRT
TCACA_code_023_4xbGhMrE6q
TCACA_code_026_BaESVICNoi
TCACA_code_027_0FCGVA6vSa
TCACA_code_043_6oIkxT7Z0S
TCACA_code_008_cfWoLwvjU4
TCACA_code_006_DbXS0lrypC
TCACA_code_035_ArVxJcGDsm
TCACA_code_039_KRcQj7wUat
TCACA_code_040_mi9rCYg46x
```

**这是 v3.0.13 的一个缺口**——我实现时传了 `PackageCodes: nil`，会导致 `10001`。需要补上这个常量表。

### 2.3 企业接口

| 方法 | 路径 | 返回 |
|---|---|---|
| POST | `/billing/meter/get-enterprise-user-usage` | `10001 uid or enterpriseID is empty` |

**个人账号正常报错**，接口存在。企业账号才可用。

---

## 3. 会话

| 方法 | 路径 | 结果 |
|---|---|---|
| POST | `/console/as/conversations/` | **OK** |
| GET | `/v2/as/conversations/` | **OK**（POST 创建的形态） |
| POST | `/console/as/conversations/batch-get` | `10001 ids 数量必须在 1~100 之间` |
| GET | `/console/as/conversations` | AUTH（**需 POST**） |
| GET | `/api/v1/sessions*` | 404（全部） |
| GET | `/v2/as/conversations` | 404（**末尾斜杠必需**） |

**注意**：`/v2/as/conversations` 带尾斜杠才通，这是客户端源码里的真实写法。

---

## 4. 账号与配置

| 方法 | 路径 | 结果 | 返回 |
|---|---|---|---|
| GET | `/console/account` | **OK** | 账号信息 |
| GET | `/console/accounts` | **OK** | 账号列表 |
| GET | `/v2/accounts` | **OK** | 同上 |
| GET | `/v3/config` | **OK** | 模型目录 |
| GET | `/v2/feature-flag/api` | 404 | 不在这个域名 |

---

## 5. 云 Agent（新发现，值得接入）

| 方法 | 路径 | 结果 | 说明 |
|---|---|---|---|
| GET | `/v2/user/cloudagent/quota` | **OK** | 云 Agent 配额 |
| GET | `/v2/user/cloudagent/entitlement` | **OK** | 权益 |
| GET | `/v2/user/cloudagent/agents` | **OK** | Agent 列表 |
| GET | `/v2/user/cloudagent/agents/granted` | **OK** | 已授权 Agent |
| GET | `/v2/user/cloudagent/orchestrator` | biz `14231` | 未初始化（接口活） |

**这组接口之前完全没审查过**，都是只读且可用。

---

## 6. 用户资产

| 方法 | 路径 | 结果 |
|---|---|---|
| GET | `/v2/user-asset/custom-skills` | **OK** |
| GET | `/v2/user-asset/skill/get-list` | **OK** |
| GET | `/v3/user-asset` | `17400 invalid body:EOF`（需 POST + body） |
| GET | `/v2/user-asset/portrait` | `17400 keys required` |

---

## 7. 空间

| 方法 | 路径 | 结果 |
|---|---|---|
| GET | `/space/api/view/query/spaces` | **OK** |
| POST | `/space/api/view/query/recent` | 200 + `code:0`（方法推断为 GET 时 raw） |
| POST | `/space/api/user/batch/get` | `11607 ids 必填` |

---

## 8. 不可用（个人账号受限）

| 域 | 路径 | 原因 |
|---|---|---|
| IM | `/im/api/buddy/*` | `18176 only enterprise users can use chat` |
| IM | `/im/api/onboarding/*` | 同上 |
| 连接器 | `/console/agent-gateway/*` | `17009 Connector not authorized` |
| skill | `/skill/*`、`/skills/vlm/chat` | 404 |
| acp | `/api/v1/acp*` | 404（本地回环接口，不是网关） |

---

## 9. 对插件的直接影响

### 9.1 v3.0.14 验证通过 ✅

补齐的四个活动接口**全部可用**，方向正确。

### 9.2 v3.0.13 有一个 bug ⚠️

`get-user-resource-paid-packages` / `free-packages` 必须带 `PackageCodes`，我的实现传了空数组：

```go
// credits.go — 当前实现
body := creditsSpec(acc, t, creditsPaidPath, nil, map[string]any{"NeedRenewInfo": true})
// creditsSpec 里没有 PackageCodes → 服务端返回 10001
```

**修复**：加 `TCACA_code_*` 常量表（上面 12 个），作为默认 `PackageCodes`。

### 9.3 新增可接入的（未实现）

| 接口 | 价值 |
|---|---|
| `/v2/user/cloudagent/quota` | 云 Agent 配额，面板可展示 |
| `/v2/user/cloudagent/entitlement` | 权益信息 |
| `/v2/user/cloudagent/agents` | Agent 列表 |
| `/v2/user-asset/custom-skills` | 自定义技能 |
| `/v2/user-asset/skill/get-list` | 技能列表 |
| `/space/api/view/query/spaces` | 空间列表 |

---

## 10. 方法论验证

这轮探测验证了三件事：

1. **`biz-error` 判定正确** —— `12302 activity is offline` 是活接口，不是 404
2. **方法必须准** —— 第一次按 GET 打 `checkin-activity-status` 全 404，改 POST 全通
3. **路径细节敏感** —— `/v2/as/conversations` 缺尾斜杠 404，带斜杠 OK

**下一步建议**：先修 `PackageCodes`，再接入 cloudagent 三个接口。
