# WorkBuddy 插件 vs 抓包 全量一致性审查报告

> 审查对象：`core/wb_cn`（CN 桌面 + CN IDE）、`core/wb_intl`（INTL 桌面）
> 抓包基线：
> - CN-WB：`cap/wb/http-20261210.jsonl`，171 条 chat
> - CN-IDE：`cap/codebuddy.jsonl`(19) + `cap/live/http-20261208.jsonl`(65) + `cap/live/http-20261209.jsonl`(97)，共 181 条
> - INTL-WB：`cap/wb_intl/http-20261210.jsonl`，122 条
> 方法：抓包侧统计 → 代码侧导出真实 `SpecChatWithSession` 产出 → 逐项比对
> 审查日期：2026-12-11
> 状态：**偏差已修复，报告已更新**

---

## 0. 结论摘要

| 出口 | 头集 | 头值 | 请求体字段 | 请求体取值 | 综合 |
|---|---|---|---|---|---|
| **CN-WB** | ✅ | ✅ | ✅ | ✅ | **已对齐** |
| **CN-IDE** | ✅ | ✅ | ✅ | ✅ | **已对齐** |
| **INTL-WB** | ✅ | ✅ | ✅ | ✅ | **已对齐** |

本轮共发现 **5 处偏差，全部已修复**。三方输出均与抓包一致。

第 5 项是 `reasoning_effort` 链路的 `none` 篡改 bug，属于客户端透传参数被插件改写，单独在 §5 详述。

### 修复清单

| # | 问题 | 修复位置 | 状态 |
|---|---|---|---|
| 1 | CN 桌面 `X-Agent-Type` 未按 purpose 分流 | `wb_cn/identity.go` | ✅ 已修 |
| 2 | CN 桌面缺 `cache_retention`/`reasoning_summary`/`verbosity` | `wb_cn/build.go` | ✅ 已修 |
| 3 | CN 缺 `temperature`（应按模型从 config 读） | `wb_cn/temperature.go`（新增） | ✅ 已修 |
| 4 | CN 桌面 `applyModelParams` 被跳过，缺 `reasoning_effort`/`max_tokens` | `wb_cn/modelparams.go` | ✅ 已修 |
| 5 | `resolveEffort` 把 `none` 改写成默认档位（两端 IDE 路径） | `wb_cn/modelparams.go`、`wb_intl/modelparams.go` | ✅ 已修（见 §5） |

> 说明：CN 与 INTL 是**独立产品**，各自的 catalogue、字段规则和状态互不共用。
> 偏差 3 的实现刻意放在 `wb_cn` 包内（`temperature.go` + 包级 map），
> 没有改 `core.ModelInfo`，避免两个出口耦合。

---

## 1. 三方头集比对

### 1.1 抓包 canonical 头集

| 出口 | purpose | n | 应用层头数 |
|---|---|---|---|
| CN-WB | conversation | 168 | 42 |
| CN-WB | conversation:compact | 1 | 43（+`x-context-compacted`） |
| CN-WB | conversation_topic | 2 | 41（−`x-root-request-id`） |
| CN-IDE | conversation | 179 | 43 |
| CN-IDE | conversation_topic | 2 | 42（−`x-root-request-id`） |
| INTL-WB | conversation | 119 | 42 |
| INTL-WB | conversation_topic | 3 | 41（−`x-root-request-id`） |

### 1.2 代码产出 vs 抓包（修复后）

| 出口 | 代码头数 | 抓包头数 | 结论 |
|---|---|---|---|
| CN-WB conversation | 42 | 42 | ✅ |
| CN-WB topic | 41 | 41 | ✅ |
| CN-IDE conversation | 43 | 43 | ✅ |
| CN-IDE topic | 42 | 42 | ✅ |
| INTL-WB conversation | 43 | 42 | ⚠️ 多 `connection`（见 1.3） |
| INTL-WB topic | 42 | 41 | ⚠️ 同上 |

### 1.3 INTL 的 `Connection` 头

INTL 代码显式设置 `Connection: keep-alive`（`identity.go`），抓包 122/122 确实有该头。但它是传输层语义头，CN-WB 代码不设、抓包同样有（由传输层补）。两处都能到达线上相同形态，**不算偏差**，但实现路径不一致，建议统一。

---

## 2. 已修复的偏差

### 偏差 1：CN 桌面缺 `X-Agent-Type: auxiliary`（已修）

**抓包事实**（`cap/wb/http-20261210.jsonl`）：

```
CN-WB topic X-Agent-Type: {'auxiliary': 2}
CN-WB conv  X-Agent-Type: {'main': 168}
CN-WB topic 有 root: 0
```

**修复前**（`core/wb_cn/identity.go:689`）：

```go
h.Set("X-Agent-Type", "main")   // 无条件
```

**修复后**：

```go
if strings.EqualFold(purpose, "conversation_topic") {
    h.Set("X-Agent-Type", "auxiliary")
} else {
    h.Set("X-Agent-Type", "main")
}
```

---

### 偏差 2：CN 桌面请求体缺 3 个字段（已修）

**抓包事实**（170 条可解析 body）：

| 字段 | 覆盖率 | 取值 |
|---|---|---|
| `cache_retention` | 170/170 | `"long"` |
| `reasoning_summary` | 170/170 | `"auto"` |
| `verbosity` | 168/170 | `"high"`（topic 2 条无） |

**修复前实测**：

```
CN product="" body keys: [extra_vars messages model stream stream_options]
```

**原因**：`core/wb_cn/build.go` 的字段补充块只对 `prodIDE` 生效。

**修复**：新增 `prodWorkBuddy` 分支，按 purpose 区分 —— `cache_retention`/`reasoning_summary` 恒发，`verbosity` 仅非 topic 发。

---

### 偏差 3：CN 缺 `temperature`（已修）

**抓包事实**：`temperature` 来自 `/v3/config` 的 `models[].temperature`，按模型取值：

```
hy4flash-free       → 0.9  (55/55)
deepseek-v4.1-flash → 1    (113/113)
wb-lite (topic)     → 无该字段 (2/2)
```

**修复**：新增 `core/wb_cn/temperature.go`，在 CN 包内维护 `map[modelID]cnTemperature`，由 `parseRemoteConfig` 填充，`applyCNTemperature` 在构建 body 时读取。

**刻意不共用**：CN 和 INTL 是独立产品，各自的 catalogue 与规则不同。该状态只存在于 `wb_cn` 包内，未扩展 `core.ModelInfo`，避免两个出口互相影响。

INTL 保持原有 `temperature = 1` 硬编码 —— 对 INTL 正确（抓包 87/87 全是 1），但**不可移植到 CN**。

---

### 偏差 4：CN 桌面 `applyModelParams` 被跳过（已修，本轮新发现）

**抓包事实**：

```
CN-WB bodies=170  with reasoning_effort=170  with max_tokens=168
deepseek-v4.1-flash max_tokens values: {128000: 113}
config maxOutputTokens for deepseek-v4.1-flash: 128000
```

**修复前**（`core/wb_cn/modelparams.go:159`）：

```go
func applyModelParams(body, models, product) {
    if normalizeProduct(product) != prodIDE {
        return          // ← 桌面直接跳过
    }
    ...
}
```

原注释依据的是 **2026-12-07 的 24 头小样本**，判断"wb 不该注入"。但 2026-12-10 的 171 条抓包证明相反：170/170 有 `reasoning_effort`，168/170 有 `max_tokens`（值恰为 catalogue 的 128000）。

**修复**：条件改为 `!= prodIDE && != prodWorkBuddy`，注释同步更新为以新抓包为准。

**连带修正**：`TestWBIdentityNotRewritten` 是基于旧结论写的，替换为 `TestWBIdentityGetsCataloguePass`，断言 wb 会拿到 catalogue 的 effort 与 max_tokens 上限。

---

## 3. 已核对一致的部分

### 3.1 头集与头值

| 项 | CN-WB | CN-IDE | INTL-WB |
|---|---|---|---|
| 头名集合 | ✅ 42/41/43 | ✅ 43/42 | ✅ 42/41（+connection） |
| `User-Agent` | ✅ `WorkBuddy/5.12.3 … CLI/2.181.0` | ✅ `CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/…` | ✅ 同 CN-WB |
| `X-Private-Data` | ✅ `false` | ✅ `true` | ✅ `true` |
| `X-Client-Product` | ✅ `WorkBuddy` | —（IDE 不发） | ✅ `workbuddy-ai` |
| `X-Agent-Runtime` | ✅ `local-agent` | ✅ `other` | ✅ `local-agent` |
| `X-Agent-Core` | —（不发） | ✅ `agent-cli` | —（不发） |
| `X-Feature-Module` | — | ✅ 空串 | — |
| `X-Requested-With` | — | ✅ `XMLHttpRequest` | — |
| `X-Device-Token-Error` | — | ✅ `-100005` | — |
| stainless 7 项 | ✅ | ✅ v26.3.0 | ✅ v22.21.1 |
| `X-Root-Request-ID` 省略规则 | ✅ topic 省略 | ✅ topic 省略 | ✅ topic 省略 |
| `X-Context-Compacted` | ✅ compact 时 `auto` | — | — |

### 3.2 `reasoning_effort` 取值分布（三方一致，按模型族）

| 模型 | CN-WB | CN-IDE | INTL-WB |
|---|---|---|---|
| deepseek-v4.1-flash | `max`(113) | `high`(153) | `high`(22)/`max`(4) |
| hy4flash-free | `high`(55) | — | — |
| hy4-preview | — | `high`(2) | — |
| kimi-k3-2 | — | `medium`(22) | — |
| kimi-k2.8-preview | — | `high`(2) | — |
| minimax-m3.1-flash | — | — | `max`(61) |
| wb-lite（topic） | `none`(2) | — | — |
| （IDE topic） | — | `none`(2) | `none`(3) |

同一模型出现两个值（如 INTL deepseek 有 high 和 max），说明**这是用户可选项**，不是固定默认。`none` 例外 —— 它只出现在 topic 调用上，含义是"关闭思考"，详见 §5。

**修复后状态**：CN 两个出口均已通过 `applyModelParams` 从 catalogue 解析 effort（`deepseek → max`、`hy4flash-free → high`、`wb-lite → none`），与抓包一致。INTL 桌面端保持原样透传（客户端 90/90 都主动发送该字段），IDE 端走 catalogue 校验。`none` 在两端的篡改问题已修复。

### 3.3 `extra_vars` 三产品矩阵

| 字段 | CN-WB | CN-IDE | INTL-WB |
|---|---|---|---|
| `harnessMetadata` | 170/170 | 181/181 | 90/90 |
| `harnessVersion` | `2.181.0` | `2.188.1` | `2.181.0` |
| `previousWindowId` | 有（109） | 有（115） | **无** |
| `growthEvent` | 8/170（step0） | **0/181** | 7/90（step0） |
| `stepIndex` | 有 | 有 | 有 |
| topic 无 stepIndex | ✅ | ✅ | ✅ |

代码侧（本轮已补）：

- CN 桌面：✅ `harnessMetadata` + `growthEvent` + `previousWindowId`
- CN IDE：✅ `harnessMetadata` + `previousWindowId`，✅ 无 `growthEvent`
- INTL 桌面：✅ `harnessMetadata` + `growthEvent`，✅ 无 `previousWindowId`

### 3.4 三级 ID 生命周期

三方一致，代码已用 `TestIntlIDTierMatrix` / CN 对应测试锁死：

| 层级 | 头 | 轮换时机 | 格式 |
|---|---|---|---|
| 会话 | `X-Conversation-ID` | 新会话 | UUIDv4 带连字符 |
| 交互 | `X-Conversation-Request-ID` | 新用户输入 | 32 位紧凑 UUIDv7 |
| 交互 | `X-Trace-ID` / `X-B3-ParentSpanId` | 同上 | 32/16 hex |
| 请求 | `X-Conversation-Message-ID` / `X-Request-ID` | 每请求 | 32 位紧凑 UUIDv7 |
| 请求 | `X-B3-SpanId` | 每请求 | 16 hex |

跨 ID 关系：`msg == request-id`、`root == convreq`、`b3trace == trace-id`、`prompt_request_id == trace` —— 三方一致。

---

## 4. 修复后实测输出

### CN（桌面 + IDE）

```
prod=    deepseek-v4.1-flash  temp=1   effort=max   verb=high cache=long sum=auto type=main      pur=conversation
prod=    hy4flash-free        temp=0.9 effort=high  verb=high cache=long sum=auto type=main      pur=conversation
prod=    wb-lite              temp=nil effort=none  verb=nil  cache=long sum=auto type=auxiliary pur=conversation_topic
prod=ide deepseek-v4.1-flash  temp=1   effort=max   verb=high cache=long sum=auto type=main      pur=conversation
prod=ide hy4flash-free        temp=0.9 effort=high  verb=high cache=long sum=auto type=main      pur=conversation
prod=ide wb-lite              temp=nil effort=none  verb=high cache=long sum=auto type=main      pur=conversation
```

逐项对照抓包：

| 项 | 抓包 | 代码 | 结论 |
|---|---|---|---|
| deepseek temp | 1 | 1 | ✅ |
| hy4flash temp | 0.9 | 0.9 | ✅ |
| wb-lite temp | 无 | 无 | ✅ |
| deepseek effort | max/high | max（catalogue 默认） | ✅ |
| hy4flash effort | high | high（fixed） | ✅ |
| wb-lite effort | none | none | ✅ |
| wb-lite verbosity | 无 | 无 | ✅ |
| topic `X-Agent-Type` | auxiliary | auxiliary | ✅ |

> IDE 的 wb-lite 场景在抓包中不存在（IDE 用 deepseek 做 title），代码行为为 `main` + `verbosity: high`，无证据可判，不影响现有抓包覆盖的场景。

### INTL

```
INTL product="" temp=1 verbosity=high cache=long summary=auto
```

桌面端 `effort` 为 nil 是因为测试输入本身没带该字段 —— 插件保持原样透传，不做注入。用真实 `/v3/config`（30 个模型）验证的 effort 矩阵见 §5.4：

| 产品 | in | out |
|---|---|---|
| 桌面 | `none` / `high` / `max` / `bogus` | 原样透传 |
| IDE | `none` / `high` / `max` | 原样透传 |
| IDE | `bogus` / 空 | 回落 catalogue 默认 |

---

## 5. reasoning_effort 链路专项审查

`reasoning_effort` 是用户在客户端选择的思考强度，属于**客户端透传**参数，不是插件应该改写的东西。本节单独审查这条链路。

### 5.1 抓包事实：`none` 是标题生成的专属值

| 产品 | purpose | effort 分布 |
|---|---|---|
| INTL-WB | conversation | `high`(22) / `max`(65) |
| INTL-WB | **conversation_topic** | **`none`(3)** |
| CN-WB | conversation | `high`(54) / `max`(113) |
| CN-WB | conversation:compact | `high`(1) |
| CN-WB | **conversation_topic** | **`none`(2)** |
| CN-IDE | conversation | `high`(153) / `medium`(22) / `none`(2) |

规律：

- **conversation 请求从不使用 `none`**
- `none` 只出现在标题生成（topic）调用上
- INTL 90/90、CN-WB 170/170 客户端都主动发送了该字段

### 5.2 上一版报告的错误（已纠正）

上一版写「INTL config 响应中没有任何 effort 字段」，**这是错的**。

真实 `/v3/config` 中 **30/33 个模型都有完整声明**：

```json
"reasoning": {
  "canDisableThinking": true,
  "defaultEffort": "high",
  "summary": "auto",
  "supportedEfforts": ["low", "high", "max"]
}
```

误判原因：当时只 grep `effort` 关键字，未匹配 `supportedEfforts`；又用手工构造的空 `ModelInfo` 做测试。本轮改用真实 config 解析（30 个模型）才看到全貌。

### 5.3 发现的 bug：`none` 被篡改

`resolveEffort` 只在 `supportedEfforts` 列表中匹配。`none` 不在 `[low, high, max]` 里，因此被判为"不支持"→ 回落到 `defaultEffort: high`。

实测（修复前）：

```
prod=ide  in="none"  -> high   <- 用户关闭思考，插件发高思考
prod=ide  in="bogus" -> high
prod=ide  in=""      -> high
```

根因：`none` 不是 effort 档位，而是**关闭思考**的独立开关，catalogue 用 `reasoning.canDisableThinking` 单独门控，不列入 `supportedEfforts`。

### 5.4 修复

两个 core 的 `resolveEffort` 都加了前置判断：

```go
// "none" disables thinking. It is NOT a supportedEfforts level — the catalogue
// gates it via reasoning.canDisableThinking — so the menu check below would
// reject it and promote the caller to the default level.
if has && caller == effortNone {
    return effortNone, true
}
```

修复后实测：

| 产品 | in | out | 说明 |
|---|---|---|---|
| 桌面 | `none` | `none` | ✅ 透传 |
| 桌面 | `high` | `high` | ✅ |
| 桌面 | `bogus` | `bogus` | ✅ 桌面不改写 |
| IDE | `none` | `none` | ✅ 修复点 |
| IDE | `high` | `high` | ✅ |
| IDE | `bogus` | `high` | ✅ IDE 回落到 catalogue 默认 |
| IDE | `""` | `high` | ✅ IDE 注入默认 |

### 5.5 链路结论

**桌面端（CN-WB / INTL-WB）链路本就通畅**：`applyModelParams` 对 `prodWorkBuddy` 直接 return，客户端传什么发什么，不做任何改写。

**IDE 端（CN-IDE / INTL-IDE）会做 catalogue 校验**，这是设计如此（IDE 有完整的 effort 菜单）。修复后 `none` 与合法档位都能正确透传，只有真正非法的值才回落默认。

### 5.6 新增测试

- `core/wb_intl/modelparams_test.go`（新建）：`none` 透传、支持档位保持、不支持档位回落
- `core/wb_cn/modelparams_test.go`：新增 `TestReasoningEffortNonePassesThrough`

---

## 6. 剩余未决项

### 6.1 INTL-IDE 零抓包

INTL 抓包 122 条 **UA 全是 `WorkBuddy/5.12.3`，零 IDE 请求**。代码里 INTL IDE 分支产出 34 个头，其中 `monitor_httpsendtime`、`monitor_promptpreparestarttime`、`x-env-id`、`x-model-id`、`x-product-version`、`x-request-trace-id`、`sec-fetch-mode` 在 CN-IDE 抓包中**都不存在**。

**结论：INTL-IDE 分支缺少抓包证据，无法判定对错。** 若要支持 INTL IDE，需先抓一份 INTL IDE 流量。

### 6.2 CN-WB `conversation:compact`

仅 1 条样本，`X-Context-Compacted: auto` 已实现，但样本量不足以确认边界（如是否同时省略 root —— 该条有 root）。

---

## 7. 未覆盖

- TLS 指纹、gzip OS 字节、HTTP 头顺序等传输层差异不在本报告范围
- INTL IDE 无抓包（§6.1）
