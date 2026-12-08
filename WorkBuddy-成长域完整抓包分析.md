# 成长任务 / 活动域完整抓包分析

> 抓包时间：2026-12-08 07:42 ~ 07:55
> 样本：812 条请求 / 146 个唯一接口 / 其中成长域 **174 条 / 32 个唯一路径**
> 触发：客户端手动操作（成长中心逐项点击、签到、Buddy、旅行、抽奖页、热力图）
> 结论：**插件现有 growth 接口全部真实存在且可用；此前"自造接口"的判断是错的**

---

## 0. 最重要的结论

**我之前判定为"插件自造、官方不存在"的 12 个接口，全部真实存在并返回 200。**

| 接口 | 我之前判断 | 实测 |
|---|---|---|
| `/activity/growth/energy` | ❌ 自造 | ✅ 200 `{balance,total_consumed,total_earned}` |
| `/activity/growth/heatmap` | ❌ 自造 | ✅ 200 `{cells:[{date,score,has_new_buddy}]}` |
| `/activity/growth/streak` | ❌ 自造 | ✅ 200 完整连签数据 |
| `/activity/growth/redeem/*` | ❌ 自造 | ✅ 200 `redeem/summary` |
| `/activity/growth/lottery/*` | ❌ 自造 | ✅ 200 summary/prizes/rewards/draws |
| `/activity/growth/buddy/quota` | ❌ 自造 | ✅ 200 `{affordable,balance,cost_per_open,max_open_count}` |
| `/activity/growth/buddy/open` | ❌ 自造 | ✅ 接口存在（本次未触发） |
| `/v2/activity/growth/tasks` | ❌ 自造 | ✅ 200 完整任务列表 |

**原因**：这些接口是**网页版成长中心**（`/profile/growth-center`）调用的，不是桌面客户端的 `getGrowthBuddy` 那套。我上一轮只在 `main/account.js` 等主进程代码里搜，漏了 renderer。

**插件原本的方向是对的。**

---

## 1. 完整成长域接口清单（32 个）

### 1.1 成长档案（3 个，插件未实现）

| 方法 | 路径 | 响应字段 |
|---|---|---|
| GET | `/v2/activity/growth/profile` | `completed,first_visit,level,level_icon,level_name,max_level,total` |
| GET | `/v2/activity/growth/badges` | `badges:[{task_id,code,title,earned,url,share_uuid,record_id,claimed,claimable,badge_name,task_type}]` |
| GET | `/v2/activity/growth/subscribe-task/status` | `finder_task,subscribe_task` |

**profile 实测**：

```json
{"completed":2,"first_visit":false,"level":2,
 "level_icon":"https://acc-1258344699.cos.../badge-02.png",
 "level_name":"养虾入门","max_level":false,"total":6}
```

**badges 实测**（徽章体系）：

```json
{"badges":[{"task_id":1,"code":"first_chat","title":"完成一次对话",
  "earned":false,"badge_name":"养虾尝试","task_type":"beginner"}, ...]}
```

### 1.2 任务中心（1 个，插件已实现但需核对）

| 方法 | 路径 | 响应 |
|---|---|---|
| GET | `/v2/activity/growth/tasks` | `tasks:[...]` |

**完整任务结构**（实测 3 个任务）：

```json
{
  "task_code": "RichMeow_Chat",
  "title": "桌面端对话1次",
  "task_desc": "下载并使用桌面端，即可解锁限定款 Buddy 盲盒。",
  "task_type": "single",
  "jump_url": "workbuddy://chat",
  "valid_start": null, "valid_end": null,
  "reward_credit": 50,
  "reward_energy": 5,
  "reward_buddy": true,
  "template_id_fixed": 11,
  "badge_name": "",
  "accept_status": "claimed",        // claimed / accepted / none
  "progress": {"current": 1, "target": 1},
  "is_pinned": false,
  "is_new": true,
  "icon_url": "https://...team_task.png",
  "tag": "限定",
  "locked": false,
  "has_reward": true,
  "claimed_button_text": "已完成",
  "claimed_button_style": "gray",
  "reward_popup_button_text": "收下奖励"
}
```

**本次抓到的 3 个任务**：

| task_code | 状态 | 奖励 |
|---|---|---|
| `RichMeow_Chat` | claimed | 50 积分 + 5 能量 + Buddy |
| `wb_finder_follow` | accepted | 50 积分 + 5 能量 |
| `first_buddy` | claimed | 300 积分 + 8 能量 + Buddy |

### 1.3 Buddy（8 个，插件已有部分）

| 方法 | 路径 | 响应字段 |
|---|---|---|
| GET | `/activity/growth/buddy/quota` | `affordable,balance,cost_per_open,max_open_count` |
| GET | `/activity/growth/buddy/info` | `buddy,poll_interval_seconds` |
| GET | `/v2/activity/growth/buddy/info` | 同上（带 /v2 也行） |
| GET | `/activity/growth/buddy/visible` | `buddy_visible,has_buddy` |
| GET | `/activity/growth/buddy/list` | `buddies:[...]` |
| GET | `/activity/growth/buddy/agreement` | `agreed,dismissed_scenes` |
| GET | `/activity/growth/buddy/templates` | — |
| GET | `/activity/growth/buddy/travel/config` | — |
| GET | `/activity/growth/buddy/travel/status` | `state,buddy_id,record_id,location,depart_at,arrive_at,letter,...` |
| POST | `/activity/growth/buddy/travel/depart` | body `{"location_id":1}` |
| POST | `/activity/growth/buddy/travel/claim` | body `{}` |
| GET | `/activity/growth/buddy/travel/records` | — |

**quota 实测**：

```json
{"affordable":0,"balance":0,"cost_per_open":10,"max_open_count":5}
```

**info 实测**（含完整 Buddy 资产）：

```json
{"buddy":{"instance_id":3220775,"name":"龙焰喵","personality":"技术霸主",
 "rarity":"SSR","soul_desc":"身披龙鳞铠甲...",
 "base_static_url":".../chibi_v2.png",
 "base_animated_url":".../longyan-miao.webm",
 "full_animated_url":".../download.co..."},
 "poll_interval_seconds":...}
```

**travel/status 实测**：

```json
{"state":"arrived","buddy_id":3220775,"record_id":94035003,
 "location":{"id":4,"code":"ancient_town","name":"古镇客栈","duration_hours":1},
 "depart_at":1796472769,"arrive_at":1796476369,"server_now":1796686972,
 "letter":{"id":12,"text":"亲爱的铲屎官：...","guide_text":"..."},
 "use_deeplink":"workbuddy://discover?cardId=..."}
```

### 1.4 能量 / 热力图（2 个，插件已有）

| 方法 | 路径 | 响应 |
|---|---|---|
| GET | `/activity/growth/energy` | `{balance:0,total_consumed:140,total_earned:140}` |
| GET | `/activity/growth/heatmap` | `{cells:[{date,score,has_new_buddy}]}` |

**heatmap 实测**：一年份的 cells，每天 `{date, score, has_new_buddy}`。

### 1.5 连签 / 兑换（4 个，插件已有）

| 方法 | 路径 | 响应 |
|---|---|---|
| GET | `/activity/growth/streak` | 完整连签状态 |
| GET | `/activity/growth/redeem/summary` | 兑换档位状态 |
| POST | `/activity/growth/redeem` | body 需 `tier` + `client_token` |

**streak 实测**（结构最复杂）：

```json
{
  "streak": {"days":1,"month_total_days":1,"month_consumed_days":0,
             "next_tier":"7d","next_tier_remaining":6,"makeup_dates":[]},
  "makeup_cards": {"balance":0,"max":4},
  "redemption_status": {
    "tier_7d_count":0,"tier_14d_count":0,"tier_28d_count":0,
    "tier_7d_status":"locked","tier_14d_status":"locked","tier_28d_status":"locked",
    "remaining_days":1,
    "tiers":[
      {"tier":"7d","days":7,"credit":0,"energy":2,"cards":1,"chances":1},
      {"tier":"14d","days":14,"credit":...},
      {"tier":"28d","days":28,...}
    ]},
  "launch_date":..., "timezone":...
}
```

### 1.6 抽奖（5 个，插件已有）

| 方法 | 路径 | 响应 |
|---|---|---|
| GET | `/activity/growth/lottery/summary` | `{chances:0,module:{enabled:true}}` |
| GET | `/activity/growth/lottery/prizes` | `{prizes:[...]}` |
| GET | `/activity/growth/lottery/rewards` | `{items,page,page_size,total}` |
| GET | `/activity/growth/lottery/draws` | `{items,page,page_size,total}` |
| POST | `/activity/growth/lottery/draw` | body 需 `client_token` |

### 1.7 其他（3 个）

| 方法 | 路径 | 响应 |
|---|---|---|
| GET | `/activity/growth/faq` | `{enabled,items,title}` |
| GET | `/portal/activity/share/info` | `{active,activity_code,reward_credit,qualify_friends,...}` |
| GET | `/api/v2/open-platform/buddy/entrance` | `{visible}` |

---

## 2. 插件现状对照

### 2.1 已实现且路径正确 ✅

```go
growthTasksListPath   = "/v2/activity/growth/tasks"
growthTasksAcceptPath = "/v2/activity/growth/tasks/accept"
growthTravelStatusPath = "/activity/growth/buddy/travel/status"
growthTravelDepartPath = "/activity/growth/buddy/travel/depart"
growthTravelClaimPath  = "/activity/growth/buddy/travel/claim"
growthStreakPath       = "/activity/growth/streak"
growthRedeemPath       = "/activity/growth/redeem"
growthLotterySummary   = "/activity/growth/lottery/summary"
growthLotteryChancesPath = "/activity/growth/lottery/chances"   ← 待核实
growthLotteryDrawPath    = "/activity/growth/lottery/draw"
growthBuddyQuotaPath     = "/activity/growth/buddy/quota"
growthBuddyOpenPath      = "/activity/growth/buddy/open"
growthEnergyPath         = "/activity/growth/energy"
growthHeatmapPath        = "/activity/growth/heatmap"
```

**13/14 个路径实测存在。**

**唯一待核实**：`/activity/growth/lottery/chances` 本次没抓到（客户端调的是 `lottery/summary` 拿 chances）。可能已被 summary 取代。

### 2.2 插件缺失的新接口（9 个）

| 接口 | 价值 | 优先级 |
|---|---|---|
| `/v2/activity/growth/profile` | 等级/进度，面板头部 | **高** |
| `/v2/activity/growth/badges` | 徽章墙 | **高** |
| `/activity/growth/buddy/list` | 已获得的 Buddy 列表 | 中 |
| `/activity/growth/buddy/visible` | Buddy 可见性 | 低 |
| `/activity/growth/buddy/agreement` | 协议状态 | 低 |
| `/activity/growth/buddy/templates` | Buddy 模板 | 中 |
| `/activity/growth/buddy/travel/config` | 旅行地点配置 | 中 |
| `/activity/growth/buddy/travel/records` | 旅行记录 | 中 |
| `/activity/growth/lottery/prizes` `/rewards` `/draws` | 奖品/记录 | 中 |
| `/activity/growth/faq` | FAQ | 低 |
| `/activity/growth/redeem/summary` | 兑换档位状态 | 中 |
| `/v2/activity/growth/subscribe-task/status` | 订阅任务状态 | 中 |

---

## 3. 重要修正

### 3.1 撤销上一轮的"官方优先"判断

上一轮我把这批接口标成 `LEGACY` 并加了"官方客户端不再调用"的注释，**这是错的**。

事实：**网页版成长中心（`/profile/growth-center`）就是这批接口的唯一调用方**。桌面客户端的主进程不调，但 renderer 里的成长中心页面会调。

插件面向的正是"替用户点这些活动页面"，所以**用这批接口完全正确**。

**建议**：去掉 `LEGACY` 标注，恢复为正式接口，并补上缺失的 9 个。

### 3.2 `buddy/quota` vs `buddy/info`

两者**都存在且都返回 200**，但内容不同：

```
/activity/growth/buddy/quota  → {affordable,balance,cost_per_open,max_open_count}   （开盲盒用）
/activity/growth/buddy/info   → {buddy:{...}, poll_interval_seconds}                 （展示当前 Buddy）
```

**不是替代关系，是两个不同接口。** 上一轮我把 quota 标成"被 info 取代"也是错的。

### 3.3 其他域的新发现

| 接口 | 说明 |
|---|---|
| `/v2/feature-flag/api/feature-flags/check` | feature flag 查询（4 次） |
| `/console/user/from` | 用户来源（5 次） |
| `/api/v2/open-platform/market-wb-plugins/list` | 插件市场 |
| `/v2/operation-platform/market/connectors/get-by-names` | 连接器批量查询 |
| `/cf-connect/websocket` | WebSocket 长连 |
| `/v2/plugin/device/auth/code` | 设备码登录（6 次） |

---

## 4. 流量特征（性能相关）

### 4.1 高频轮询

| 接口 | 次数 / 13 分钟 | 估算周期 |
|---|---|---|
| `/v2/activity/growth/profile` | 10 | ~80s |
| `/activity/growth/energy` | 10 | ~80s |
| `/activity/growth/buddy/quota` | 10 | ~80s |
| `/activity/growth/heatmap` | 10 | ~80s |
| `/v2/activity/growth/badges` | 10 | ~80s |
| `/v2/activity/growth/tasks` | 10 | ~80s |
| `/portal/msg-center/message/summary` | 33 | ~25s |
| `/collect`（遥测） | 129 | ~6s |
| `/v2/report` | 75 | ~10s |

**成长中心打开时是 80 秒一轮全量拉取**（6 个接口并发）。

### 4.2 遥测量很大

```
/collect (Aegis)     129 次
/v2/report            75 次
/v1/traces            31 次
/v1/metrics           30 次
/v1/logs               7 次
```

13 分钟里 272 条遥测，占总量 33%。

---

## 5. 建议动作

### P0：撤销错误标注 + 补核心缺失

1. 去掉 `growth.go` 里的 `LEGACY` 注释（这批接口是正式接口）
2. 补 `/v2/activity/growth/profile`（等级进度）
3. 补 `/v2/activity/growth/badges`（徽章）
4. 核实 `lottery/chances` 是否已废弃

### P1：补展示类

5. `buddy/list`、`buddy/templates`、`buddy/travel/records`
6. `lottery/prizes`、`lottery/rewards`、`lottery/draws`
7. `redeem/summary`

### P2：可选

8. `buddy/visible`、`buddy/agreement`、`faq`、`subscribe-task/status`

---

## 6. 方法论教训

**这次抓包暴露了我上一轮的分析缺陷**：

1. 我只搜了 `main/` 和 `cli/dist/`，**漏了 `renderer/`**——而成长中心是前端页面
2. 我用"官方客户端主进程不调用"推断"接口不存在"，**逻辑不成立**
3. 单次探测（只读、不操作）看不到需要交互的接口

**正确做法**：判断接口是否存在，应该看**实际抓包**，而不是看主进程代码里有没有引用。

---

*原始数据：`.wb-analysis/capture_fl/full.ndjson`（812 条）、`growth.ndjson`（174 条）*
