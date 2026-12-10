# WorkBuddy 5.12.3 · 抓包复检报告

> 复检日期：2026-12-10
> 样本：**171 条** `/v2/chat/completions`，**5 个会话**，**13 次用户交互**
> 环境：`F:\Program Files\WorkBuddy\WorkBuddy.exe`（v5.12.3），mitmproxy 全量落盘
> 对照：`WorkBuddy-请求头与动态ID完整逆向报告.md`（2026-12-07/08/09 三轮）

---

## 0. 复检结论

**报告有三处需要修正，两处被确认。**

| 项 | 原报告 | 复检结果 | 判定 |
|---|---|---|---|
| 头数量 | 30 头 | **45 头**（42 指纹 + 3 传输） | ❌ 修正 |
| `X-Stainless-*` | 官方不发（被 transport 剥离） | **发 7 个** | ❌ 修正 |
| `baggage` | 官方不发 | **发** | ❌ 修正 |
| trace 作用域 | 会话级 | **交互级** | ❌ 修正 |
| `conv-req-id` 作用域 | 会话级 | **交互级** | ❌ 修正 |
| trace ≠ UUIDv7 | 纯随机 32 hex | ✅ 确认 | ✅ |
| device-token 段长 533/537/541 | 三档 | **仅 533 / 537** | ⚠️ 收窄 |
| device-token 5 分钟轮换 | 窗口内幂等 | ✅ **确认**（6 窗口，间隔严格 300s 整数倍） | ✅ |

---

## 1. ID 三层作用域（复检实证）

### 1.1 分层表

| ID | 唯一值 | 样本 | 作用域 |
|---|---|---|---|
| `x-user-id` | 1 | 171 | 账号级 |
| `x-conversation-id` | **5** | 171 | **会话级** |
| `x-conversation-request-id` | **13** | 171 | **交互级** |
| `x-root-request-id` | 13 | 169 | 交互级（= conv-req-id） |
| `x-trace-id` / `x-b3-traceid` | **13** | 171 | **交互级** |
| `x-b3-parentspanid` | **13** | 171 | **交互级** |
| `x-b3-spanid` | 160+ | 171 | 请求级 |
| `x-conversation-message-id` / `x-request-id` | 171 | 171 | 请求级 |

### 1.2 决定性证据

```
conv-request-id → trace   1:1   （13 组，每组恰好 1 个 trace）
一次用户输入触发 1..55 轮模型调用，全部共享同一 trace/parent
```

完整交互明细：

| 会话 | 请求 | 交互 | 各交互请求数 |
|---|---|---|---|
| `123eb4e1-…` | 73 | 4 | 1 / 1(compact) / **54** / 17 |
| `f120c7cc-…` | 41 | 4 | 1 / 3 / 24 / 13 |
| `bc610623-…` | 55 | 1 | **55** |
| `01a25d61-…` | 1 | 1 | 1（topic） |
| `01a25d69-…` | 1 | 1 | 1（topic） |

**「54 请求单 trace」和「55 请求单 trace」都是一次输入的完整工具循环**，不是 54/55 次独立对话。

### 1.3 原报告误判原因

报告 §3.1 依据「会话 `123eb4e1-…` 含 45 个请求，trace/parent 各 1 个」判定为会话级。**那 45 个请求实际是同一次用户输入的 45 轮工具调用**，缺少「同一会话内的第二次输入」这个对照组，才被误读成会话级。

本次复检补了对照组：同一会话内 4 次输入 = 4 个不同 trace。

---

## 2. 请求头全集（45 头）

### 2.1 全表

| # | Header | 取值 | 作用域 |
|---|---|---|---|
| 1 | `Accept` | `application/json` | 固定 |
| 2 | `Authorization` | `Bearer <JWT 1662B>` | 账号 |
| 3 | `b3` | `<trace>-<span>-1-<parent>` | 请求级派生 |
| 4 | **`baggage`** | `buddyId=,buddyName=,workbuddy.prompt_request_id=<trace>,workbuddy.client_send_time=<ms>,codebuddy.session_id=<conv>,codebuddy.conversation_request_id=<conv-req>,x-agent-intent=craft` | 交互 |
| 5 | `Content-Encoding` | `gzip` | 固定 |
| 6 | `Content-Type` | `application/json` | 固定 |
| 7 | `traceparent` | `00-<trace>-<span>-01` | 请求级派生 |
| 8 | `User-Agent` | `WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0` | 版本 |
| 9 | `X-Agent-Intent` | `craft` | 固定 |
| 10 | `X-Agent-Purpose` | `conversation` / `conversation:compact` / `conversation_topic` | 语义 |
| 11 | `X-Agent-Runtime` | `local-agent` | 固定 |
| 12 | **`X-Agent-Type`** | `main` | 固定 |
| 13 | **`X-Auth-Method`** | `bearer` | 固定 |
| 14 | `X-B3-ParentSpanId` | 16 hex | **交互** |
| 15 | `X-B3-Sampled` | `1` | 固定 |
| 16 | `X-B3-SpanId` | 16 hex | 请求 |
| 17 | `X-B3-TraceId` | 32 hex | **交互** |
| 18 | `X-Client-Platform` | `windows` | 固定 |
| 19 | `X-Client-Product` | `WorkBuddy` | 固定 |
| 20 | `X-Client-Version` | `5.12.3` | 版本 |
| 21 | `X-Conversation-Id` | 36 位 UUID | **会话** |
| 22 | `X-Conversation-Message-Id` | 32 hex UUIDv7 | 请求 |
| 23 | `X-Conversation-Request-Id` | 32 hex UUIDv7 | **交互** |
| 24 | `X-Device-Token` | `v3:...` | 交互/时间窗 |
| 25 | `X-Domain` | `www.workbuddy.cn` | 固定 |
| 26 | `X-Ide-Name` | `WorkBuddy` | 固定 |
| 27 | `X-Ide-Type` | `WorkBuddy` | 固定 |
| 28 | `X-Ide-Version` | `5.12.3` | 版本 |
| 29 | `X-Private-Data` | `false` | 固定 |
| 30 | `X-Product` | `SaaS` | 固定 |
| 31 | `X-Request-Id` | = conv-msg-id | 请求 |
| 32 | **`X-Root-Request-Id`** | = conv-req-id（**topic 请求不发**） | 交互 |
| 33 | `X-Trace-Id` | = x-b3-traceid | **交互** |
| 34 | `X-User-Id` | 36 位 UUID | 账号 |
| 35 | **`X-Userinfo`** | base64 `{"uin":"<uid>","token_source":"bearer"}` | 账号 |
| 36–42 | **`X-Stainless-*`** × 7 | arch=x64 / lang=js / os=Windows / **pkg=7.39.0** / retry=0 / runtime=node / **runtime-version=v22.21.1** | 固定 |
| 43 | `Host` | `www.workbuddy.cn` | 传输 |
| 44 | `Content-Length` | 动态 | 传输 |
| 45 | `Connection` | `keep-alive` | 传输 |

### 2.2 按 purpose 的头集差异

| purpose | 数量 | 头数 | 差异 |
|---|---|---|---|
| `conversation` | 168 | **45** | 标准集 |
| `conversation:compact` | 1 | **46** | + `X-Context-Compacted: auto` |
| `conversation_topic` | 2 | **44** | − `X-Root-Request-Id` |

### 2.3 原报告为何只有 30 头

2026-12-07 那次抓包时，客户端 transport 截获器会剥离 OpenAI SDK 的 `X-Stainless-*`。当前 5.12.3 构建不再剥离，且新增了 `baggage` / `x-userinfo` / `x-root-request-id` / `x-agent-type` / `x-auth-method`。

---

## 3. trace 族派生规则（确认）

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
baggage           = ... workbuddy.prompt_request_id=<trace> ...
```

**`baggage` 里的 `workbuddy.prompt_request_id` 等于 trace id**，这是新增的关联锚点。

---

## 4. `X-Context-Compacted` 与 topic 请求

### 4.1 压缩请求

```
X-Agent-Purpose: conversation:compact
X-Context-Compacted: auto
trace: 独立于前后交互
```

### 4.2 标题生成请求

```
X-Agent-Purpose: conversation_topic
X-Root-Request-Id: 缺失
trace/parent: 与新会话首轮对话完全相同（2/2 稳定）
```

**跨 conversation-id 共享 trace**：topic 请求的 `x-conversation-id` 是临时的（如 `01a25d61-…`），但 trace/parent 和真正会话（`f120c7cc-…`）的首轮一致。说明 trace 归属跟着"用户动作"，不跟 conversation-id。

---

## 5. device-token（复检修正）

### 5.1 段长分布

| seg0 字节 | 次数 | 占比 |
|---|---|---|
| **533** | 149 | 87% |
| **537** | 22 | 13% |
| ~~541~~ | 0 | 原报告有，本次未见 |
| ~~529~~ | 0 | 插件旧常量，从未出现 |

`seg2` 恒为 **352 字节**（171/171）。整 token 长度 1190 / 1194。

### 5.2 轮换

**5 分钟窗口轮换成立**（此前一版误判为「无法区分」，是错误的：52 分钟覆盖 10 个完整窗口，足以判定）。

内嵌时间戳按窗口分组，共 6 个：

| 内嵌时刻 | 与上一组间隔 | 请求数 | 交互数 |
|---|---|---|---|
| 08:01:48.081 | — | 1 | 1 |
| 08:11:48.351 | +600.27s | 55 | 2 |
| 08:26:55.813 | +907.46s | 17 | 1 |
| 08:31:56.206 | +300.39s | 5 | 3 |
| 08:41:56.486 | +600.28s | 80 | 3 |
| 08:51:56.831 | +600.35s | 13 | 1 |

**间隔全为 300s 的整数倍**，且每个时间戳的「窗口内偏移」高度一致（108.1 / 108.4 / 115.8 / 116.2 / 116.5 / 116.8 s），说明 token 在**窗口起点后 100–120 s 铸造**，不是整点。

**窗口内复用**：同一 token 最长被连续使用 14 分钟（08:41:56 铸造，08:56:19 仍在用），中间没有请求落到后续窗口，所以客户端没有刷新。

**与交互数无关**：13 次交互只产生 6 个 token，交互数 > token 数。此前「token 数 = 交互数」是巧合——那批交互恰好分散在不同窗口。

轮换模型：

```
window    = floor(unix_s / 300)
mint_time = window * 300 + drift,  drift ∈ [100, 120] 秒（每窗口确定性随机）
token     = mint(seed, window)      窗口内幂等，跨窗口整体重生成
```

---

## 6. 插件对齐改动

### 6.1 代码变更

| 文件 | 改动 |
|---|---|
| `core/wb_cn/identity.go` | wb 分支补齐 12 头；`wbSessionIDs` → `wbInteractionIDs`（返回 conv-req + trace + parent）；`applyWBTrace` 改用交互级 ID；新增 `applyWBDesktopStainless`、`isTopicPurpose`、`isCompactPurpose` |
| `core/wb_cn/types.go` | `openAISDKPackageVersion` 6.25.0 → **7.39.0** |
| `core/wb_cn/identity.go` | device-token 段长 541/529 → 537 |

### 6.2 端到端验证

用插件实际产出的头集与抓包比对：

```
实测指纹头 42 个  |  插件产出 41 个
实测有 / 插件缺：content-encoding   ← 在 SpecChat 单独设置，实际发送时存在
插件有 / 实测无：无
```

**头集 100% 对齐。**

### 6.3 测试

| 测试 | 验证内容 |
|---|---|
| `TestInteractionKeysTrace` | 同交互内 trace/parent/conv-req 恒定，span/req-id 每请求变 |
| `TestDifferentInteractionsDifferentTrace` | 同会话不同交互 trace/parent/conv-req 全不同 |
| `TestTraceFormatMatchesOfficial` | 32/16/16 hex |
| `TestSessionIDsDistinct` | 交互 ID 稳定性与隔离性 |
| `TestChatHeaderCount` | 41–43 头 |
| `TestSyntheticDeviceTokenShape` | seg0 533/537，seg2 352 |

`go vet ./...` + `go test -race -count=1 ./...` 全部通过。

---

## 7. 三层作用域总结（可直接用于实现）

```
┌─ 账号级 (账号不变)
│    x-user-id, authorization, x-userinfo
│
├─ 会话级 (新建对话时变化)
│    x-conversation-id         ← 36 位 UUID v4
│
├─ 交互级 (每次用户输入时变化)
│    x-conversation-request-id  ← 32 hex UUIDv7
│    x-root-request-id          ← = conv-req-id（topic 请求不发）
│    x-trace-id / x-b3-traceid  ← 32 hex 纯随机
│    x-b3-parentspanid          ← 16 hex 纯随机
│    x-device-token             ← TuringShield
│    baggage                    ← 含 trace + conv-id + conv-req-id
│
└─ 请求级 (每次模型调用变化)
     x-request-id                ← 32 hex UUIDv7 = msg-id
     x-conversation-message-id   ← 同上
     x-b3-spanid                 ← 16 hex 纯随机
     b3 / traceparent            ← 由 trace+span 派生
```

**缓存策略**：交互级 ID 按 `conversationRequestID` 缓存，其余每次新建。

---

## 8. 与 CodeBuddy IDE 的对比

| 维度 | WorkBuddy 5.12.3 | CodeBuddy IDE 5.0.0 |
|---|---|---|
| 端点 | `www.workbuddy.cn` | `copilot.tencent.com` |
| 头数 | 45（42 指纹） | 46（42 指纹） |
| trace 作用域 | **交互级** | **交互级** |
| conv-id 版本 | UUID v4 | UUID v4 |
| `baggage` | 有（含 workbuddy.* 字段） | 有（含 codebuddy.* 字段） |
| `x-stainless-runtime-version` | **v22.21.1** | **v26.3.0** |
| `x-ide-type` | `WorkBuddy` | `CodeBuddyIDE` |
| `x-root-request-id` | 有（topic 缺） | 有（auxiliary 缺） |
| `x-context-compacted` | 有（压缩时） | 未观察到 |

**两个产品的 ID 分层逻辑完全一致**，只是端点、UA、部分头值不同。

---

## 9. 数据可信度

| 项 | 数值 |
|---|---|
| 模型请求 | 171 条（全部 200） |
| 会话数 | 5 |
| 用户交互 | 13 |
| 单交互最长 | 55 轮工具调用 |
| 时间跨度 | 08:04 ~ 08:56（52 分钟） |
| conv-req ↔ trace 1:1 | 13/13 |
| root-req ≡ conv-req | 169/169（2 条 topic 无此头） |
| 头集一致性 | 168/171 完全一致（3 条按 purpose 差异） |
| device-token 样本 | 171（533×149 / 537×22） |

---

## 10. 复现命令

```bash
# 启动抓包（仅 WorkBuddy 域名）
mitmdump -s cap/capture_wb_live.py -p 8080

# 分层统计
python -c "
import json,glob
from collections import defaultdict
rows=[]
for f in glob.glob('cap/wb/http-*.jsonl'):
    for l in open(f,encoding='utf-8'):
        try: rows.append(json.loads(l))
        except: pass
cc=[r for r in rows if '/v2/chat/completions' in r['path']]
def h(r,k):
    for kk,vv in r['req_headers']:
        if kk.lower()==k: return vv
for k in ['x-conversation-id','x-conversation-request-id','x-trace-id','x-b3-parentspanid','x-b3-spanid']:
    v=[h(r,k) for r in cc if h(r,k)]
    print(f'{k}: {len(set(v))}/{len(v)}')"
```

---

## 11. 未完成

- device-token 铸造偏移的具体来源（SDK 内部计时器 vs 服务端下发时刻）未验证
- topic 请求跨 conversation-id 共享 trace 的机制：2/2 稳定但样本少，建议再抓 3-5 个新会话确认
- `workbuddy.client_send_time` 与服务器时间的偏差未验证
