# CodeBuddy CN 数据流向全景分析报告

> 对象：`F:\Program Files\CodeBuddy CN\CodeBuddy CN.exe` v5.0.0
> 方法：mitmproxy 中间人全量抓包 + 令牌复用主动枚举（33 个端点）
> 时间：2026-12-08 16:36–17:55
> 样本：`cap/codebuddy.jsonl`（112 条，请求侧）、`cap/enum_results.json`（33 端点）、`cap/credits_raw.json`（58 KB 积分账本）
> 范式：对齐 `WorkBuddy-客户端通信架构分析报告.md` / `WorkBuddy-抓包交叉验证报告.md`

---

## 0. 数据流向总图

```
┌─────────────────────────────────────────────────────────────────────────┐
│                         CodeBuddy CN v5.0.0                             │
│                                                                         │
│  ┌──────────────┐   JSON-RPC   ┌──────────────────┐                     │
│  │  IDE 扩展     │───stdio────▶│ agent-harness.exe │                     │
│  │ (genie 3.10) │              │  (Bun, 2.188.1)   │                     │
│  └──────┬───────┘              └────────┬──────────┘                     │
└─────────┼───────────────────────────────┼───────────────────────────────┘
          │                               │
          │ 全部经 http.proxy             │
          ▼                               ▼
   ┌──────────────────────────────────────────────────┐
   │           copilot.tencent.com (APISIX)           │
   │           ↑ EdgeOne CDN 前置                      │
   └───┬──────┬──────┬──────┬──────┬──────┬──────┬───┘
       │      │      │      │      │      │      │
    ┌──▼──┐┌──▼──┐┌──▼──┐┌──▼──┐┌──▼──┐┌──▼──┐┌──▼──┐
    │积分 ││模型 ││模型 ││账号 ││知识库││消息 ││遥测 │
    │计费 ││推理 ││元数据││鉴权 ││MCP  ││中心 ││埋点 │
    └─────┘└─────┘└─────┘└─────┘└─────┘└─────┘└─────┘
```

**一句话总结数据流向**：

1. **控制面**：IDE 启动 → 拉 `/v3/config`（模型清单/功能开关）→ `/v2/plugin/accounts`（账号）→ 每 ~10s 轮询积分账本
2. **推理面**：用户输入 → harness 组装请求 → `/v2/chat/completions`（SSE）→ 工具循环（每 2.5s 一轮）→ 结果
3. **计量面**：每次模型调用 → `/v2/report`（token 用量 + 设备指纹）→ 服务端按 credits 系数扣积分
4. **积分面**：`get-user-resource` 返回 37 个资源包的容量/已用/剩余

---

## 1. 域名矩阵

| 域名 | 角色 | 实测 | 说明 |
|---|---|---|---|
| `www.workbuddy.cn` | **PRIMARY** | 0 次 | 源码定义的 API 主域 |
| `copilot.tencent.com` | **ALTERNATE** | **112 次（100%）** | 当前实际全量走这里 |
| `wb.tencentbuddy.com` | BACKUP | 仅探测 | 故障转移备份 |
| `static.workbuddy.cn` | 静态资源 | 2 次 | skills 包/图标 |
| `www.codebuddy.cn` | 登录域 | 1 次 | Keycloak realm |
| `galileotelemetry.tencent.com` | 遥测 | 未触发 | Aegis/Galileo |

源码（`cli/dist-server/4417.cjs`）：

```js
CN_SAAS_CORE_API_PRIMARY_ORIGIN   = "https://www.workbuddy.cn";
CN_SAAS_CORE_API_ALTERNATE_ORIGIN = "https://copilot.tencent.com";
CN_SAAS_CORE_API_BACKUP_ORIGIN    = "https://wb.tencentbuddy.com";
CN_SAAS_CORE_API_FRONT_DOORS      = [PRIMARY, ALTERNATE];
```

> **关键**：`workbuddy.cn` 与 `codebuddy.cn` 共用同一套后端（ALTERNATE 都指向 `copilot.tencent.com`），这是 WorkBuddy 与 CodeBuddy 能互通的根本原因。

---

## 2. 积分域（重点，与 WorkBuddy 对照修正）

### 2.1 接口存活实测（33 个探针）

| 接口 | 结果 | 判定 |
|---|---|---|
| `POST /v2/billing/meter/get-user-resource` | **200 / 58 KB** | ✅ **唯一有效积分查询接口** |
| `POST /v2/billing/meter/get-user-resource-summary` | 404 | ❌ 已下线 |
| `POST /v2/billing/meter/get-user-resource-paid-packages` | 404 | ❌ 已下线 |
| `POST /v2/billing/meter/get-user-resource-free-packages` | 404 | ❌ 已下线 |
| `POST /v2/billing/meter/get-payment-type` | 200 | ✅ |
| `POST /v2/billing/meter/get-free-user-upgrade` | 404 | ❌ |
| `POST /v2/billing/meter/get-enterprise-user-usage` | 400 | ⚠️ 需企业账号 |
| `POST /v2/billing/meter/checkin-activity-status` | 200 | ✅ 签到状态 |
| `POST /v2/billing/meter/daily-checkin` | 200 | ✅ 签到动作 |

> ⚠️ **与 WorkBuddy 分析相反**：WorkBuddy 报告说 `get-user-resource` 是旧接口、`summary/paid-packages/free-packages` 是新接口。**CodeBuddy CN 实测恰好相反** —— `get-user-resource` 是唯一活的，另外三个全 404。说明两产品后端版本已分叉。

### 2.2 积分账本真实结构（`get-user-resource`）

```
data.Response.Data
├── TotalCount: 37           # 资源包数量
├── TotalDosage: 2167        # 总容量
└── Accounts[37]             # 每包明细
```

单个资源包字段（腾讯云 TCACA 计表层）：

```json
{
  "AccountId": 5378113605580831000,
  "Uin": "330127964634",
  "AppId": 1508463049,
  "DealName": "20261202126340077076566306",
  "PackageCode": "TCACA_code_007_nzdH5h4Nl0",
  "PackageName": "CodeBuddy个人版国内运营裂变包",
  "ProductCode": "p_tcaca",
  "ProductName": "腾讯云代码助手",
  "SubProductCode": "sp_tcaca_codebuddyide_bonus_pack",
  "SubProductName": "腾讯云代码助手 (IDE) - 赠送包",
  "CapacityUnit": "credits",
  "CapacitySize": 5,          "CapacityUsed": 5,          "CapacityRemain": 0,
  "CapacitySizePrecise": "5", "CapacityUsedPrecise": "5","CapacityRemainPrecise": "0",
  "CycleStartTime": "2026-12-02 14:50:08",
  "CycleEndTime": "2026-12-09 14:50:07",
  "ExpiredTime": "2026-12-07 15:55:07",
  "RemainCycles": 0, "TotalCycles": 1,
  "Region": "ap-others", "Zone": "ap-others-4",
  "Status": 3,
  "AccountAttributes": [
    {"Key":"grantSource","Value":"growth_travel","Type":3},
    {"Key":"payerType","Value":"0","Type":5},
    {"Key":"payerUin","Value":"330127964634","Type":5},
    {"Key":"grantReason","Value":"成..."}
  ]
}
```

### 2.3 账本聚合（实测本账号）

| 套餐名 | 包数 | 总量 | 已用 | 剩余 |
|---|---|---|---|---|
| CodeBuddy个人版国内运营裂变包 | 36 | 1914 | 247 | 1667 |
| CodeBuddy个人体验版 | 1 | 500 | 0 | 500 |
| **合计** | **37** | **2167** | **247** | **1667** |

**发放来源分布**（`grantSource`）：

| 来源 | 包数 | 含义 |
|---|---|---|
| `growth_travel` | 19 | 增长活动（旅行/裂变） |
| `daily_checkin` | 15 | **每日签到** |
| `growth_task_RichMeow_Chat` | 1 | 任务奖励（聊天） |
| `compensation_deepseekv4.1flash_discount` | 1 | 补偿（模型折扣） |

**状态分布**：`Status 0` × 31（有效）、`Status 3` × 6（已用完/过期）。

> **数据流闭环**：签到 → 生成 `daily_checkin` 来源的资源包 → 对话消耗 → `CapacityUsed` 递增 → 用完转 `Status 3`。

### 2.4 签到域实测

**状态查询** `POST /v2/billing/meter/checkin-activity-status`：

```json
{
  "active": true,
  "today_checked_in": false,
  "streak_days": 37,
  "daily_credit": 100,
  "today_credit": 100,
  "total_credits": 3700,
  "start_time": "2026-09-30 00:00:00",
  "end_time": "2026-12-31 23:59:59",
  "theme_name": "Buddy加油站",
  "season": 10,
  "activity_name": "Buddy应用",
  "claim_button_text": "立即领取",
  "action_button": {
    "show": true,
    "text": "体验Buddy应用",
    "action": "workbuddy://home?openBuddySwitcher=true"
  }
}
```

**执行签到** `POST /v2/billing/meter/daily-checkin`（实测已执行）：

```json
{ "credit": 100, "streak_days": 38, "is_streak_day": false }
```

> 实测确认：`streak_days` 从 37 → 38，发放 100 credits。签到成功即生成一条新的 `daily_checkin` 资源包。

**注意 `action_button.action`**：`workbuddy://home?openBuddySwitcher=true` —— 服务端可下发 **URI scheme 跳转**，这是跨产品联动入口。

### 2.5 支付类型

```json
POST /v2/billing/meter/get-payment-type → {"paymentType":"free"}
```

---

## 3. 模型域

### 3.1 模型清单来源：服务端 `/v3/config` 覆盖本地

| 来源 | 模型数 | 说明 |
|---|---|---|
| 本地 `product.json`（静态） | 36 | 打包时快照，**已过期** |
| 服务端 `/v3/config`（实测） | **26** | 运行时权威 |
| 设置页实际显示 | 17 | 再经用户偏好/可见性过滤 |

**服务端实时清单（26 个，实测）**：

| id | name | 上下文 | 输出 | credits |
|---|---|---|---|---|
| `auto` | Auto | 256k | 32k | — |
| `hy4std` | Hy4 | 960k | 64k | x0.29 |
| `hy4flash` | Hy4 flash | 960k | 64k | x0.03 |
| `step-5` | Step-5 | 1M | 64k | x0.33 |
| `space-bunny` | Space-Bunny | 1M | 128k | x0.08 |
| `minimax-m4` | MiniMax-M4 | 1M | 128k | x0.35 |
| `deepseek-v4.1-flash` | Deepseek-V4.1-Flash | 1M | **393k** | **x0.11** |
| `deepseek-v4-pro` | Deepseek-V4-Pro | 1M | 393k | x0.51 |
| `glm-5.4` | GLM-5.4 | 1M | 32k | x0.69 |
| `glm-5.3` | GLM-5.3 | 1M | 131k | x0.69 |
| `glm-5.3-flash` | GLM-5.3-Flash | 1M | 131k | x0.08 |
| `glm-5.2` | GLM-5.2 | 1M | 131k | x0.79 |
| `kimi-k3.1-pro` | Kimi-K3.1-Pro | 1M | 32k | x0.97 |
| `kimi-k3-1` | Kimi-K3 | 1M | **1048k** | x1.62 |
| `kimi-k2.8-preview` | Kimi-K2.8-Preview | 1M | 131k | x0.77 |
| `minimax-m3.1-flash` | MiniMax-M3.1-Flash | 1M | 128k | x0.08 |
| `mimo-v2.6-pro` | Xiaomi MiMo-V2.6-Pro | 1M | 128k | x0.13 |
| `deepseek-v4-flash` | Deepseek-V4-Flash | 1M | 50k | x0.17 |
| `codewise-completions` | 补全 | — | 256 | — |
| `codewise-rewrite` | 改写 | — | 256 | — |
| `codewise-default-model-v2` | Default | 96k | 32k | — |
| `hunyuan-image-alpha` | 图片生成 | — | — | x5.00 |
| `nes-gf` | NES 预测 | — | 256 | — |
| `codewise-jump` | 跳转 | — | 256 | — |
| `wb-lite` | wb-lite | — | — | — |

> **`credits` 字段就是计费系数**：`x0.11` 表示该模型每 token 消耗 0.11 倍基准积分。

### 3.2 模型运行时状态接口

**忙闲** `POST /v2/chat/busy`：

```json
{"code":0,"data":[
  {"model":"deepseek-v4.1-flash","busy_level":"idle"},
  {"model":"deepseek-v4-pro","busy_level":"idle"},
  {"model":"glm-5.3","busy_level":"idle"}
]}
```

**额度进度** `POST /v2/chat/rate-limit/progress`：

```json
{"code":0,"data":{"models":null}}     // 当前账号无免费额度限制
```

**队列** `POST /v2/chat/queue/status`：

```json
{"code":0,"data":{"status":"expired","message":"queue.expired.title"}}
```

### 3.3 模型请求完整数据流

```
用户输入 "say hi in one word"
  │
  ├─▶ [1] POST /v2/chat/completions   (x-agent-type: main)
  │      body: 87 KB, messages=4, tools=22
  │      resp: SSE 流式
  │
  ├─▶ [2] harness 解析 tool_calls → 执行 Bash
  │
  ├─▶ [3] POST /v2/chat/completions   (第 2 轮，含 tool 结果)
  │      body: 93 KB
  │
  ├─▶ [4] POST /v2/report  × N        (每步埋点)
  │      chat_request_send / chat_tool_action / chat_message_response
  │
  └─▶ [5] POST /v1/traces             (OTel span，40-60s 批量)
```

**实测 body 关键参数**：

```json
{
  "model": "deepseek-v4.1-flash",
  "messages": [4],
  "tools": [22],
  "temperature": 1,
  "max_tokens": 128000,
  "stream": true,
  "stream_options": {"include_usage": true},
  "reasoning_effort": "high",
  "verbosity": "high",
  "cache_retention": "long",
  "reasoning_summary": "auto",
  "extra_vars": {"harnessMetadata": "{...stepIndex,contextWindowId,agent.depth}"}
}
```

---

## 4. 计量与遥测域（积分扣减的数据源）

### 4.1 遥测事件全景（实测 8 类）

| eventCode | 触发时机 | 关键字段 |
|---|---|---|
| `chat_request_send` | 用户发消息 | inputLength、mode、isMaxMode、VCS 信息 |
| `chat_message_send` | 单轮请求发出 | historyCount、stepCount、compactionCount |
| `chat_message_response` | 单轮响应完成 | **inputToken/outputToken/cachedTokens**、finishReason |
| `chat_request_response` | 整个请求结束 | **累计 token**、toolCallCount |
| `chat_tool_action` | 每次工具调用 | toolName、toolStatus、toolCallId |
| `agent_task_completed` | 任务完成 | duration_ms、**qimei36** |
| `agent_task_failed` | 任务失败 | 错误码 |
| `chat_message_status` | 状态变更 | — |

### 4.2 每次模型调用的 token 计量（实测）

```json
{
  "eventCode": "chat_message_response",
  "requestModelId": "deepseek-v4.1-flash",
  "responseModelId": "deepseek-v4.1-flash",
  "inputToken": 23028,
  "outputToken": 232,
  "totalToken": 23260,
  "cachedTokens": 20224,        // 命中缓存
  "cachedWriteTokens": 2804,    // 写入缓存
  "cachedMissTokens": 0,
  "finishReason": "tool_calls",
  "firstTokenAt": 1796721804150,
  "presentAt": 1796721804197
}
```

**整请求汇总**：

```json
{
  "eventCode": "chat_request_response",
  "toolCallCount": 4,
  "inputToken": 79605,
  "outputToken": 1637,
  "totalToken": 81242,
  "cachedTokens": 69632,
  "cachedWriteTokens": 9973
}
```

> **积分扣减公式推断**：
> `消耗积分 ≈ (inputToken - cachedTokens) × 输入单价 + cachedTokens × 缓存单价 + outputToken × 输出单价`，再乘模型 `credits` 系数。
> `deepseek-v4.1-flash` 系数 `x0.11`，本次 81k token 大约消耗 0.91 credits（与界面对话显示 "积分 0.91" 吻合）。

### 4.3 设备指纹：全部在遥测 body 里，不在请求头

**这是本次抓包最重要的发现之一。**

| 字段 | 实测值 | 说明 |
|---|---|---|
| `machineId` | `1044ed0b-f7e0-4a26-ac52-fae30a4649c0` | UUID v4，持久化 |
| `qimei36` | `5dc2555795d943c3301965d9300014917711` | **腾讯 QIMEI 设备指纹** |
| `sessionId` | `b96d4e3a-4a11-48df-a6af-408ef621ded6` | 会话级 UUID |
| `os` | `win32` | |
| `arch` | `x64` | |
| `osVersion` | `10.0.22000` | Windows 11 21H2 |
| `cpuModel` | `Intel(R) Core(TM) i3-10100 CPU @ 3.60GHz` | **CPU 型号** |
| `cpuCores` | `8` | |
| `memorySize` | `7` | GB |
| `timezone` | `Asia/Shanghai` | |
| `ideType` / `ideName` | `CodeBuddyIDE` | |
| `ideVersion` | `5.0.0` | |
| `userId` | `d05fbfea-...` | |
| `vcsType` / `vcsBranchName` | `git` / `main` | **代码仓库信息** |

> **与 WorkBuddy 对照**：WorkBuddy 分析里 `X-Device-Id-List`(Qimei) 也是"头里 0 次，在遥测 body 里"。**CodeBuddy CN 完全一致** —— QIMEI 只出现在 `agent_task_completed` 事件的 `qimei36` 字段。

### 4.4 `/v2/report` 是匿名上报

```http
POST /v2/report
user-agent: CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/...
x-product: SaaS
x-request-id: 9c11e1a03f5f46cdb66f1535592ad4d3
x-requested-with: XMLHttpRequest
```

**不带** `authorization` / `x-user-id` / `x-device-token`。身份完全靠 body 里的 `userId` + `machineId` + `qimei36`。

### 4.5 `/v1/traces` 独立通道

```http
user-agent: OTel-OTLP-Exporter-JavaScript/0.52.1
content-length: 108149
```

Resource：`service.name=codebuddy-code`、`service.version=2.188.1`、`extName=coding-copilot`。

---

## 5. 账号与鉴权域

### 5.1 账号信息

```json
POST/GET /v2/plugin/accounts → {
  "accounts": [{
    "uid": "d05fbfea-a998-4e7a-a051-a9efb34cad8e",
    "nickname": "130****8561",
    "uin": "330127964634",
    "type": "personal",
    "lastLogin": true,
    "pluginEnabled": true,
    "phoneNumber": "130****8561",
    "isCurrentOneIdPersonal": true,
    "logOutEnable": false
  }]
}
```

### 5.2 JWT 结构

```json
{
  "iss": "https://www.codebuddy.cn/auth/realms/copilot",
  "sub": "d05fbfea-a998-4e7a-a051-a9efb34cad8e",
  "preferred_username": "130******1",
  "login_method": "phone",
  "terminal_type": "desktop",
  "token_source": "enterprise_switch",
  "platform": "web",
  "ctx": {"client_host": "112.97.47.85"},
  "exp": 1799138938
}
```

Keycloak 签发，`ctx.client_host` 记录出口 IP（风控锚点）。

---

## 6. 其他业务域

| 域 | 接口 | 实测响应 |
|---|---|---|
| 知识库 | `GET /v2/knowledge-bases` | 200，返回 `preset1..presetN` 预设库（腾讯云API/微信支付/TDesign…） |
| MCP 市场 | `GET /v2/market-mcp-server/servers` | 200，26 KB |
| 活动 | `GET /v2/activity/banner` | `{"code":12302,"msg":"activity is offline"}` |
| 消息中心 | `GET /v2/msg-center/message/summary` | 200，见下 |
| 更新 | `GET /v2/update?...` | 204 |

**消息中心响应**：

```json
{
  "total": 0,
  "server_time": 1796723515682,
  "poll_interval": 30,
  "pending_popup": 0,
  "unicast_total": 0,
  "broadcast_total": 0,
  "identity": {"uid": "...", "tenant_id": "personal", "product_code": "codebuddy"},
  "degraded": false
}
```

> `poll_interval: 30` 由**服务端下发**，客户端据此调整轮询周期（默认 30s）。

---

## 7. 时序与轮询（实测）

| 请求 | 间隔 | 说明 |
|---|---|---|
| `billing/meter/get-user-resource` | **~10 s** | **最高频轮询** |
| `chat/completions`（工具循环） | 2.4–2.7 s/轮 | agent 循环 |
| `/v2/report` | 每次模型调用前后 | 事件驱动 |
| `/v1/traces` | 40–60 s | OTel 批量 |
| `msg-center/summary` | 30 s（服务端控制） | 仅 `pending_popup>0` 才拉详情 |
| `/v2/update` | 启动 + 30s 一次 | 之后不再 |

**无 WebSocket / 无长连接心跳**。

---

## 8. 与 WorkBuddy 的对照

| 维度 | WorkBuddy 5.12.3 | CodeBuddy CN 5.0.0 | 差异 |
|---|---|---|---|
| 主 API 域 | `www.workbuddy.cn` | `copilot.tencent.com`（ALTERNATE） | ⚠️ 不同前置 |
| 模型网关 | `copilot.tencent.com/v2/chat/completions` | 同 | ✅ 一致 |
| 鉴权 | Bearer + X-User-Id/X-Enterprise-Id | 同 | ✅ 一致 |
| 设备指纹 | QIMEI(头里无) + TuringShield | QIMEI(遥测 body) + TuringShield | ✅ 一致 |
| `x-private-data` | `false` | **`true`** | ⚠️ 相反 |
| `x-agent-runtime` | `local-agent` | **`other`**（主对话）/ `local-agent` | ⚠️ 部分 |
| UA | `WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0` | `CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/...` | ⚠️ 格式不同 |
| 会话传输 | ACP over Streamable HTTP (SSE 长连接) | **纯 HTTP + SSE**，无 ACP | ❌ 架构不同 |
| 积分接口 | `summary`+`paid-packages`+`free-packages` | **`get-user-resource`**（其余全 404） | ❌ **相反** |
| 签到接口 | `checkin-activity-status` / `daily-checkin` | 同 | ✅ 一致 |
| 模型清单来源 | 本地 product.json | 服务端 `/v3/config` 覆盖 | ⚠️ 不同 |
| 遥测 | Aegis + Galileo | `/v2/report` + `/v1/traces` | ⚠️ 不同通道 |

---

## 9. 关键结论

1. **积分接口方向与 WorkBuddy 相反**：CodeBuddy CN 用 `get-user-resource`（58 KB 全量账本），WorkBuddy 用的三个接口在 CN 全部 404。两者后端已分叉，不能混用。

2. **积分是"资源包账本"模型，不是单一余额**：37 个独立包，每个有周期、来源、状态。签到/增长/任务/补偿各生成独立包。

3. **积分扣减数据源在遥测，不在业务接口**：`/v2/report` 的 `chat_request_response` 事件携带完整 token 用量（含 cache 命中），服务端据此扣费。`get-user-resource` 只返回**结果**，不返回**过程**。

4. **设备指纹三重冗余**：`machineId`（UUID）+ `qimei36`（腾讯 QIMEI）+ `x-device-token`（TuringShield）。前两者在 body，后者在 header。

5. **模型清单是动态的**：服务端 `/v3/config` 覆盖本地 product.json，26 个 vs 36 个，差异包括新增 `Step-5`/`Space-Bunny`/`GLM-5.4`/`MiniMax-M4`。

6. **`credits` 字段即计费系数**：`deepseek-v4.1-flash` = x0.11，`kimi-k3-1` = x1.62，`hunyuan-image-alpha` = x5.00。

7. **服务端可下发 URI scheme 跳转**：签到接口的 `action_button.action = workbuddy://home?openBuddySwitcher=true`，是跨产品联动通道。

8. **`/v2/report` 和 `/v1/traces` 完全匿名**：不带任何认证头，身份靠 body 内字段，理论上可被无认证伪造。

---

## 10. 产物清单

| 文件 | 内容 |
|---|---|
| `cap/capture_codebuddy.py` | 请求侧抓包 addon |
| `cap/capture_codebuddy_full.py` | 请求+响应全量抓包 addon |
| `cap/codebuddy.jsonl` | 112 条请求记录 |
| `cap/enum_results.json` | 33 端点枚举结果 |
| `cap/credits_raw.json` | 积分账本原始响应（58 KB） |
| `cap/v3config.json` | 服务端模型配置（42 KB） |
| `cap/enumerate_apis.py` | 接口枚举脚本 |
| `cap/token.txt` / `cap/uid.txt` | 复用凭证（**敏感，用完删除**） |

---

## 11. 未覆盖 / 边界

- **`/v2/completions`（行内补全）**：未触发，需实际敲代码。
- **`/computer-use/vlm/chat`**：未触发，需开电脑操作。
- **`get-enterprise-user-usage`**：需企业账号（当前 400）。
- **积分消耗明细**：探测的 4 个候选路径全 404，**该版本客户端可能不提供逐笔明细**，只有汇总账本。
- **`galileotelemetry.tencent.com`**：未触发 Aegis 上报。
- **QIMEI 生成算法**：原生 SDK，未逆向。
- **`token.txt` 已写入磁盘**：建议分析完成后 `rm cap/token.txt cap/uid.txt`。
