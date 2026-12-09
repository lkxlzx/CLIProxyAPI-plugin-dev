# CodeBuddy IDE · 动态 ID 逆向分析报告

> 样本：160 条 `/v2/chat/completions` 200 响应（`cap/live/http-*.jsonl`，2026-12-08 ~ 12-09）
> 结构：4 个会话，主会话 157 条 / 45 次用户交互 / 覆盖 193 分钟
> 方法：抓包统计 → harness 源码逆向 → 交叉验证
> 对照：`WorkBuddy-请求头与动态ID完整逆向报告.md`（wb 侧，独立实现）

---

## 0. 结论摘要

**IDE 与 WorkBuddy 的 ID 分层结构相同，但作用域边界不同。**

| 层级 | WorkBuddy | **CodeBuddy IDE** |
|---|---|---|
| 会话级（conversation-id 不变） | trace / parent / conv-req | `x-conversation-id` **仅此一项** |
| **交互级（每次用户输入）** | — | **trace / parent / conv-req / root-req** |
| 请求级（每次模型调用） | span / req-id / msg-id | span / req-id / msg-id |

**关键差异**：WorkBuddy 的 trace 跨整个会话恒定；**IDE 的 trace 是「一次用户交互」一个**——同一会话里用户发第二句话，trace 就变了。

---

## 1. 抓包统计：四层作用域

### 1.1 全局唯一性

| Header | 唯一值 | 样本 | 比例 | 判定 |
|---|---|---|---|---|
| `x-user-id` | 1 | 160 | 0.6% | 账号级 |
| `x-conversation-id` | 4 | 160 | 2.5% | **会话级** |
| `x-conversation-request-id` | 48 | 160 | 30.0% | 交互级 |
| `x-root-request-id` | 46 | 158 | 29.1% | 交互级 |
| `x-trace-id` | 48 | 160 | 30.0% | 交互级 |
| `x-b3-traceid` | 48 | 160 | 30.0% | 交互级 |
| `x-b3-parentspanid` | 48 | 160 | 30.0% | 交互级 |
| `x-device-token` | 48 | 160 | 30.0% | 交互级（见 §5） |
| `x-b3-spanid` | 133 | 160 | 83.1% | 请求级 |
| `x-conversation-message-id` | 160 | 160 | 100% | 请求级 |
| `x-request-id` | 160 | 160 | 100% | 请求级 |

### 1.2 主会话内部（157 请求）

按 `x-conversation-id = 8902bb6d-…` 过滤后：

```
conversation-request-id 数量 = 45   ← 等于用户输入次数
每组请求数分布: 1,1,1,…,2,3,3,4,5,5,6,6,7,8,8,8,9,10,10,13,18
最长一组 18 个请求 = 一次提问触发的 18 轮工具调用循环
```

**决定性验证**：

```
conv-req-id → trace      1:1  ✅（45 组，每组只有 1 个 trace）
trace       → conv-req-id 1:1  ✅（45 个 trace，每个只属于 1 组）
x-root-request-id ≡ x-conversation-request-id   100%（158/158）
```

---

## 2. 源码逆向：harness 的 TraceStart

### 2.1 触发点

`agent-harness.exe` 中 `AgentRunInterceptor.intercept`：

```js
intercept(fd) {
  let Dp = fd.session;
  // 跳过条件
  if (!Dp?.id || fd.skipRun || fd.recordOnly
      || Dp.meta?.parentSessionId        // 子 agent
      || SessionUtils.isSubAgent(Dp)) return;

  let Fl = getEffectiveAgentPurpose(Dp);
  if (isAuxiliaryPurpose(Fl)            // conversation_topic 等
      || isCompactionPurpose(Fl)        // 压缩
      || Dp.traceId                     // ← 已有 trace 就跳过
      || Dp.conversationRequestRootSpan
      || isTracingDisabledByUser()) return;

  try {
    // 优先继承上游 traceparent 的 traceId
    let Ml = parseW3CTraceparent(
        currentTurnContext()?.inboundCarrier.traceparent)?.traceId;

    let Gc = traceService.startTrace(SPAN_NAME_INTERACTION, Ml);
    Dp.conversationRequestRootSpan = Gc;
    let { effectiveTraceId: Sd } = resolveEffectiveTraceId(Dp, Gc);
    logger.info("[cbc-kw=TRACE] [TraceStart] internal run bound interaction trace", Sd);
  } catch (Ml) { ... }
}
```

### 2.2 关键语义

| 代码 | 含义 |
|---|---|
| `Dp.traceId` 已存在 → return | **一次交互只建一次 trace**，后续请求复用 |
| `isAuxiliaryPurpose` → return | 标题生成等辅助请求**不建 trace** |
| `startTrace(SPAN_NAME_INTERACTION, 上游traceId)` | span 名是 **INTERACTION**，不是 conversation |
| `inboundCarrier.traceparent` | 若上游给了 traceparent，**继承其 traceId** |

**这是抓包规律的直接解释**：trace 的作用域 = 一次 interaction（用户按下回车到 agent 停止），不是整个 conversation。

### 2.3 子 agent 的 trace 继承

```js
// SUBAGENT_START
let J = parentSession?.conversationRequestRootSpan;
if (J) k = J.startSpan(SPAN_NAME_SUBAGENT);     // 父 span 下开子 span
else {
  let ua = parseW3CTraceparent(parent?.traceparent);
  ua ? k = startTrace(SUBAGENT, ua.traceId, undefined, ua.spanId)  // 继承
     : k = startTrace(SUBAGENT);                                    // 新建
}
...
q.parentSpanId = $n["X-B3-SpanId"];
```

子 agent 的 `parentSpanId` **取父会话的 spanId**，形成完整链路。

### 2.4 conversationRequestId 生成

```js
// 每次用户提交
let eA = resolvePreassignedConversationRequestId(items, pending)
      ?? generateConversationRequestId();
admitRequestOwner(session, eA, "prompt");
```

- 客户端可通过 `_meta['codebuddy.ai/conversationRequestId']` **预指定**
- 否则调用 `generateConversationRequestId()` 生成（UUIDv7）
- 也可由环境变量 `CODEBUDDY_CONVERSATION_REQUEST_ID` 注入

### 2.5 request-id / message-id 生成

```js
// 每次模型调用
let Au = generateUUID().replace(/-/g, "");   // ← UUIDv7 去横线
let au = {
  messageId: Au,
  conversationRequestId: getEffectiveConversationRequestId(session),
  stepSeq: allocateModelStepSeq(session),
  attemptNo: 1,
  ...
};
```

---

## 3. 交叉验证：源码 vs 抓包

| 源码行为 | 抓包验证 | 结果 |
|---|---|---|
| `Dp.traceId` 存在即跳过 | 同 conv-req 组内 trace 恒定（45/45 组） | ✅ |
| `isAuxiliaryPurpose` 跳过 | `conversation_topic` 请求 trace 与主流程不同 | ✅ |
| 每次 prompt 生成新 conv-req | 45 次输入 = 45 个 conv-req | ✅ |
| request-id 用 UUIDv7 | 160/160 均 `01a2…` 前缀 + version=7 | ✅ |
| message-id ≡ request-id | 160/160 完全相等 | ✅ |
| root-request-id = conv-req-id | 158/158 相等 | ✅ |
| span 每请求新建 | 133/160 唯一（同 conv-req 内 15 组有变化） | ✅ |

### 3.1 UUIDv7 时间戳自洽

```
x-request-id = 01a2580296c17cd3a5aace97d26f9960
前 48 位 01a2580296c1 → 2026-12-08 23:34:54.401
实际请求时刻        → 2026-12-08 23:34:58.741
偏差 +4.34s（构造早于发出）✅
```

160 条样本时间戳**单调递增，0 次回退**。

### 3.2 conversation-id 的两种版本

| 值 | 版本 | 场景 |
|---|---|---|
| `b96d4e3a-4a11-48df-…` | **v4** | 历史会话（2 个） |
| `8902bb6d-be61-4fe5-…` | **v4** | 主会话 |
| `01a25803-3475-7909-…` | **v7** | auxiliary 请求（2 个） |

**规律**：真实会话用 **v4**（随机，无时间戳）；只有辅助请求的临时 conversation-id 用 v7。

---

## 4. trace 族派生规则

### 4.1 同源派生（160/160 成立）

```
trace  = 32 hex 纯随机（非 UUIDv7，无时间前缀）
span   = 16 hex
parent = 16 hex

X-Trace-ID        = trace
X-B3-TraceId      = trace
X-B3-SpanId       = span
X-B3-ParentSpanId = parent
traceparent       = "00-" + trace + "-" + span + "-01"
b3                = trace + "-" + span + "-1-" + parent
```

验证：`b3` 与 `traceparent` 的 trace/span 段 100% 一致；`b3` 第 4 段 = `x-b3-parentspanid`。

### 4.2 与 WorkBuddy 的差异

| 项 | WorkBuddy | IDE |
|---|---|---|
| trace 作用域 | 整个 conversation | **一次 interaction** |
| `baggage` 头 | 无 | **有**：`x-agent-intent=craft,codebuddy.session_id=…,codebuddy.conversation_request_id=…` |
| parent 来源 | 会话初始化时随机 | 上游 traceparent 或随机 |

---

## 5. device-token

```
主会话 157 请求 → 45 个唯一 token
每个 conv-req 组内 token 恒定
```

与 conv-req 同步轮换，粒度是**每次交互**（不是 WorkBuddy 的 5 分钟时间窗）。

---

## 6. `x-agent-purpose`

| 值 | 次数 | model | 说明 |
|---|---|---|---|
| `conversation` | 158 | deepseek-v4.1-flash / kimi-k3-2 | 正常对话 |
| `conversation_topic` | 2 | deepseek-v4.1-flash | 标题生成 |

与 WorkBuddy 不同：IDE 的 `conversation_topic` **不绑定 wb-lite 模型**，而是复用当前模型。

---

## 7. 插件当前实现 vs 实测

### 7.1 `applyIDETrace`（`core/wb_cn/identity.go:530`）

```go
func applyIDETrace(h http.Header, conversationID, conversationRequestID string) {
    trace  := wbRandomHex(16)   // 每次新生成
    span   := wbRandomHex(8)
    parent := wbRandomHex(8)    // 每次新生成
    ...
}
```

### 7.2 差距

| 项 | 实测 | 插件 | 状态 |
|---|---|---|---|
| trace 作用域 | 一次交互（同 conv-req 恒定） | 每请求随机 | ❌ **不一致** |
| parent 作用域 | 一次交互 | 每请求随机 | ❌ **不一致** |
| span | 每请求 | 每请求 | ✅ |
| 格式（32/16/16 hex） | ✅ | ✅ | ✅ |
| b3/traceparent 同源 | ✅ | ✅ | ✅ |
| baggage 三元素 | ✅ | ✅ | ✅ |

**结论**：插件把 IDE 的 trace 当成了请求级，实际是**交互级**。同一轮对话的 18 个工具调用请求，在插件下会得到 18 个不同的 trace，而官方是同一个。

### 7.3 修复方向

trace 缓存 key 应该是 **conversationRequestID**（每次用户输入一个），不是 conversationID：

```go
// 期望行为
func applyIDETrace(h, conversationID, conversationRequestID string) {
    // 按 conv-req 缓存，同一次交互内 trace/parent 恒定
    trace, parent := ideInteractionTrace(conversationRequestID)
    span := wbRandomHex(8)   // 每请求变
    ...
}
```

缓存需要设 TTL 或容量上限，因为交互数量远多于会话数。

---

## 8. 完整 ID 生命周期表（IDE）

| ID | 生成时机 | 算法 | 作用域 | 缓存 key |
|---|---|---|---|---|
| `x-user-id` | 登录 | 服务端分配 | 账号 | — |
| `x-conversation-id` | 新建会话 | UUIDv4 | 会话 | 持久化 |
| `x-conversation-request-id` | **每次用户输入** | UUIDv7 去横线 | 交互 | conversationRequestId |
| `x-root-request-id` | 同 conv-req | = conv-req-id | 交互 | 同上 |
| `x-trace-id` / `x-b3-traceid` | 同 conv-req | 32 hex 随机 | 交互 | 同上 |
| `x-b3-parentspanid` | 同 conv-req | 16 hex 随机 | 交互 | 同上 |
| `x-b3-spanid` | 每次模型调用 | 16 hex 随机 | 请求 | — |
| `x-conversation-message-id` | 每次模型调用 | UUIDv7 去横线 | 请求 | — |
| `x-request-id` | 同上 | = message-id | 请求 | — |
| `x-device-token` | 每次交互 | TuringShield | 交互 | 同上 |

---

## 9. 数据可信度

| 项 | 数值 |
|---|---|
| 总样本 | 160 条 200 响应 |
| 会话数 | 4 |
| 主会话请求 | 157 |
| 用户交互 | 45 |
| 单次交互最长 | 18 轮工具调用 |
| 时间跨度 | 193 分钟 |
| UUIDv7 时间戳验证 | 160/160 自洽，0 回退 |
| conv-req ↔ trace 1:1 | 45/45 |
| root-req ≡ conv-req | 158/158 |
| 头集一致性 | 46 头，19/19 主请求完全一致 |

---

## 10. 复现命令

```bash
# 统计分层
python -c "
import json,glob
rows=[]
for f in glob.glob('cap/live/http-*.jsonl'):
    for l in open(f,encoding='utf-8'):
        try: rows.append(json.loads(l))
        except: pass
cs=[r for r in rows if '/v2/chat/completions' in r['path'] and r['status']==200]
def h(r,k):
    for kk,vv in r['req_headers']:
        if kk.lower()==k: return vv
for k in ['x-conversation-id','x-conversation-request-id','x-trace-id','x-b3-parentspanid','x-b3-spanid']:
    vals=[h(r,k) for r in cs if h(r,k)]
    print(k, len(set(vals)), '/', len(vals))"

# 解码 UUIDv7 时间戳
python -c "import datetime;print(datetime.datetime.fromtimestamp(int('01a2580296c1',16)/1000))"
```

---

## 11. 未完成

- 子 agent（`parentSessionId`）的 trace 继承未实测（需触发 Task 工具）
- 重试场景（`attemptNo > 1`）的 span 行为未实测
- `conversation_topic` 的 conversation-id 为何用 v7 未深究
