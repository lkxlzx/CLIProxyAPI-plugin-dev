# WorkBuddy 国内版 · 请求头与动态 ID 完整逆向报告

> **样本**：2026-12-07 / 12-08 / 12-09 三轮抓包
> **规模**：1723 条请求（WorkBuddy 客户端），72 条 `/v2/chat/completions`，293 个 device-token 实例，8 个轮换窗口
> **账户**：本机真实国区账号（`workbuddy-cn-<redacted>`）
> **方法**：mitmproxy 全量落盘 → 逐头比对 → 时间戳反解 → 跨样本一致性验证

---

## 目录

1. [模型请求头全景](#1-模型请求头全景)
2. [UUIDv7 族：request-id / conversation-id](#2-uuidv7-族request-id--conversation-id)
3. [会话级 vs 请求级判定](#3-会话级-vs-请求级判定)
4. [b3 / traceparent 派生规则](#4-b3--traceparent-派生规则)
5. [x-device-token 结构（重点）](#5-x-device-token-结构重点)
6. [5 分钟轮换机制](#6-5-分钟轮换机制)
7. [与 CLIProxyAPI 的会话传递](#7-与-cliproxyapi-的会话传递)
8. [IDE（CodeBuddy CN）差异](#8-idecodebuddy-cn差异)
9. [插件对齐状态与遗留](#9-插件对齐状态与遗留)

---

## 1. 模型请求头全景

### 1.1 请求集

```
POST https://www.workbuddy.cn/v2/chat/completions
Content-Encoding: gzip
```

**72/72 请求全部 gzip 压缩**。头数量恒为 **30 个**。

### 1.2 30 个头全表

| # | Header | 示例 / 取值 | 类别 |
|---|---|---|---|
| 1 | `Accept` | `application/json` | 固定 |
| 2 | `Authorization` | `Bearer <JWT>` | 账号级 |
| 3 | `b3` | `7578c069…a721da246-0df9ea02…f99b-1-350f0109…0e66` | 请求级派生 |
| 4 | `Content-Encoding` | `gzip` | 固定 |
| 5 | `Content-Type` | `application/json` | 固定 |
| 6 | `traceparent` | `00-7578c069…-0df9ea02…-01` | 请求级派生 |
| 7 | `User-Agent` | `WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0` | 版本级 |
| 8 | `X-Agent-Intent` | `craft` | 固定 |
| 9 | `X-Agent-Purpose` | `conversation` / `conversation_topic` | 请求级 |
| 10 | `X-Agent-Runtime` | `local-agent` | 固定 |
| 11 | `X-B3-Parentspanid` | `350f0109f01e0e66` | **会话级** |
| 12 | `X-B3-Sampled` | `1` | 固定 |
| 13 | `X-B3-Spanid` | `0df9ea029ed8f99b` | **请求级** |
| 14 | `X-B3-Traceid` | `7578c069708e4484a7d19d6a721da246` | **会话级** |
| 15 | `X-Client-Platform` | `windows` | 固定 |
| 16 | `X-Client-Product` | `WorkBuddy` | 固定 |
| 17 | `X-Client-Version` | `5.12.3` | 版本级 |
| 18 | `X-Conversation-Id` | `01a25937-6259-7ad9-a768-ca7385c889fe` | 会话级 |
| 19 | `X-Conversation-Message-Id` | `01a2593762fc7b07a046d1e1859ccb64` | 请求级 |
| 20 | `X-Conversation-Request-Id` | `01a2593762aa75a5a934879e90c2a85b` | **会话级** |
| 21 | `X-Device-Token` | `v3:AAAA…` | **5 分钟轮换** |
| 22 | `X-Domain` | `www.workbuddy.cn` | 固定 |
| 23 | `X-Ide-Name` | `WorkBuddy` | 固定 |
| 24 | `X-Ide-Type` | `WorkBuddy` | 固定 |
| 25 | `X-Ide-Version` | `5.12.3` | 版本级 |
| 26 | `X-Private-Data` | `false` | 固定 |
| 27 | `X-Product` | `SaaS` | 固定 |
| 28 | `X-Request-Id` | `01a2593762fc7b07a046d1e1859ccb64` | 请求级 |
| 29 | `X-Trace-Id` | `7578c069…`（= X-B3-Traceid） | **会话级** |
| 30 | `X-User-Id` | `<uid>` | 账号级 |

### 1.3 稳定性分层

| 层 | 头 | 变化条件 |
|---|---|---|
| **常量** | Accept / Content-Encoding / Content-Type / X-Agent-Intent / X-Agent-Runtime / X-B3-Sampled / X-Client-Platform / X-Client-Product / X-Domain / X-Ide-Name / X-Ide-Type / X-Private-Data / X-Product | 不变 |
| **版本** | User-Agent / X-Client-Version / X-Ide-Version | 客户端升级 |
| **账号** | Authorization / X-User-Id | 换账号 |
| **会话** | X-B3-Traceid / X-B3-Parentspanid / X-Conversation-Id / X-Conversation-Request-Id / X-Trace-Id | 新会话 |
| **请求** | b3 / traceparent / X-B3-Spanid / X-Conversation-Message-Id / X-Request-Id | 每请求 |
| **时间窗** | X-Device-Token | **5 分钟** |
| **语义** | X-Agent-Purpose | 标题生成时变 |

### 1.4 `X-Agent-Purpose` 的两种取值

```
conversation        × 68   (95%)
conversation_topic  ×  4   (5%)
```

**判定条件**：`model == "wb-lite"`。

`conversation_topic` 请求的特征：

```json
{"model":"wb-lite",
 "messages":[{"role":"system",
   "content":"Generate a concise, sentence-case title (3-7 words) that captures the main topic or goal of this session..."}]}
```

这是会话标题生成调用，与正常对话分离。

---

## 2. UUIDv7 族：request-id / conversation-id

### 2.1 字节布局

32 位小写 hex，即 UUIDv7 去掉横线：

```
01a2593762fc7b07a046d1e1859ccb64
│└──┬──┘││└──┬──┘│└────┬────┘
│   │   ││   │   └─── 62 位随机
│   │   │└───┘
│   │   └─ version = 7（第 13 字符）
│   └───── 48 位毫秒时间戳
└───────── 前导 0
```

### 2.2 时间戳自洽验证

| 抓包时刻 | x-request-id | 解码（UTC+8） | 偏差 |
|---|---|---|---|
| 13:12:12 | `01a2593762fc…` | 13:12:11.772 | -0.23s |
| 13:12:15 | `01a259376b95…` | 13:12:13.973 | -1.03s |
| 13:13:11 | `01a259384976…` | 13:13:10.774 | -0.23s |
| 13:13:15 | `01a259384f7a…` | 13:13:12.314 | -2.69s |

偏差恒为负且小（-0.2 ~ -2.7s），符合「构造时刻早于抓包记录时刻」。

### 2.3 只有 chat 接口用 UUIDv7

365 条 `x-request-id` 按接口统计：

| 接口 | 样本 | UUIDv7 |
|---|---|---|
| `/v2/chat/completions` | 48 | **48/48** |
| `/v2/report` | 66 | 0/66 |
| `/portal/msg-center/message/summary` | 34 | 0/34 |
| `/v2/user/cloudagent/conversations` | 25 | 0/25 |
| 其余 60+ 接口 | 192 | 0/192 |

**其他接口是纯随机 32 hex**（version 位杂乱：4/1/8/e/c/7/2…）。

结论：模型请求走独立的 SDK 层（UUIDv7 生成器），业务接口用普通随机。

### 2.4 `X-Request-Id ≡ X-Conversation-Message-Id`

**48/48 完全相等**。不是两个独立生成值。

### 2.5 `X-Conversation-Id` 两种版本

| conversation-id | 版本 | 解码时间 |
|---|---|---|
| `01a25937-6259-7ad9-…` | **v7** | 2026-12-09 13:12:11.609 |
| `01a25938-492f-7444-…` | **v7** | 2026-12-09 13:13:10.703 |
| `123eb4e1-481d-4e6e-…` | v4 | — |
| `635c3807-047e-49af-…` | v4 | — |

**规律**：新建会话用 UUIDv7（带创建时间戳），历史会话保持原 v4。

---

## 3. 会话级 vs 请求级判定

### 3.1 决定性样本

会话 `123eb4e1-481d-4e6e-b859-7494a654a37f` 包含 **45 个 chat 请求**：

| 字段 | 45 请求中的不同取值数 | 作用域 |
|---|---|---|
| `x-b3-traceid` | **1** | 会话 |
| `x-b3-parentspanid` | **1** | 会话 |
| `x-conversation-request-id` | **1** | 会话 |
| `x-b3-spanid` | 45 | 请求 |
| `x-request-id` | 45 | 请求 |
| `x-conversation-message-id` | 45 | 请求 |

### 3.2 实际序列（前 6 条）

```
trace=7e4ce20626ec4ddd91c1df2af6d34b3a parent=29e9d0c713ecfcb8 span=228b4e4ecfd5472f
trace=7e4ce20626ec4ddd91c1df2af6d34b3a parent=29e9d0c713ecfcb8 span=2aee2438cefdea0b
trace=7e4ce20626ec4ddd91c1df2af6d34b3a parent=29e9d0c713ecfcb8 span=6ff58d4296a1770d
trace=7e4ce20626ec4ddd91c1df2af6d34b3a parent=29e9d0c713ecfcb8 span=83625e5d6aefc92b
trace=7e4ce20626ec4ddd91c1df2af6d34b3a parent=29e9d0c713ecfcb8 span=cdab7827fe140570
trace=7e4ce20626ec4ddd91c1df2af6d34b3a parent=29e9d0c713ecfcb8 span=3f978d13429a9d75
```

### 3.3 新建会话切换

```
01a25937（v7 新会话，2 请求）
  trace=7578c069708e4484a7d19d6a721da246  parent=350f0109f01e0e66
  span=0df9ea029ed8f99b
  span=0032d231d21e7d95

01a25938（v7 新会话）
  trace=7e4ce20626ec4ddd91c1df2af6d34b3a  parent=29e9d0c713ecfcb8
  …（进入 45 请求的长会话）
```

**结论**：trace/parent 在会话开始时一次性生成，跨会话必换。

---

## 4. b3 / traceparent 派生规则

### 4.1 同源派生

```
trace  = 32 hex（随机，非 UUIDv7）
span   = 16 hex
parent = 16 hex

traceparent       = "00-" + trace + "-" + span + "-01"
b3                = trace + "-" + span + "-1-" + parent
X-B3-Traceid      = trace
X-B3-Spanid       = span
X-B3-Parentspanid = parent
X-Trace-Id        = trace
```

**验证**：48/48 请求中 b3 内嵌的 span/parent 与独立头完全一致。

### 4.2 trace 不是 UUIDv7

所有 trace 样本均为扁平随机 hex，**无时间前缀**：

```
7578c069708e4484a7d19d6a721da246   ← 13:12
7e4ce20626ec4ddd91c1df2af6d34b3a   ← 长会话
bec47a30fed34992bf151271e6be009f   ← 12-08
```

对比同一时刻 `x-request-id = 01a2593762…`，trace 明显不带时间戳。

**含义**：如果误用 UUIDv7 生成 trace，等于在 trace 里泄漏时间戳——真实客户端不会这样。

### 4.3 完整示例

```
traceparent = 00-7578c069708e4484a7d19d6a721da246-0df9ea029ed8f99b-01
b3          = 7578c069708e4484a7d19d6a721da246-0df9ea029ed8f99b-1-350f0109f01e0e66
```

---

## 5. x-device-token 结构（重点）

### 5.1 整体格式

```
v3:<base64(seg0)>#<seg1>#<base64(seg2)>
```

- 三段，`#` 分隔
- **标准 padded base64**（非 URL-safe）
- `seg1` 恒为字面量 `"0"`

### 5.2 段长分布（436 个真实样本，两轮合计）

| seg0 字节 | seg2 字节 | 次数 |
|---|---|---|
| **533** | 352 | 227 |
| **537** | 352 | 66 |
| 541 | 352 | 143 |

- seg0：533 / 537 / 541，步长 4
- seg2：**恒为 352 字节**
- 整 token 长度：1190（533）/ 1194（537）/ 1198（541）

### 5.3 seg0 二进制布局

```
偏移   长度  内容
[0:3]   3    00 00 00           固定（version 高字节）
[3:9]   6    uint48 大端毫秒     ← 时间戳
[9:]    -    随机密文
```

**字节 3 的双重身份**：既承载 version 的低字节（`0x01`），又承载时间戳的最高字节。

读取版本号（服务端视角）：`seg0[0:4]` 作大端 uint32 = **1**。

### 5.4 时间戳解码验证

| 抓包 | seg0[3:9] hex | 解码（UTC+8） | 偏差 |
|---|---|---|---|
| 13:11:18 | `01a2593664c6` | 13:11:06.694 | -11.3s |
| 13:11:26 | `01a2593664c6` | 13:11:06.694 | -19.3s |
| 13:16:35 | `01a2593a2ee9` | 13:16:06.933 | -28.1s |

偏差恒为负且**随时间累积**（-11s → -19s → -28s），说明 token 在**窗口起点生成、窗口内复用**。

### 5.5 前缀分布（跨天）

```
12-08:  00000001 a252e6ed  ×80
        00000001 a252e257  ×66
        00000001 a252eb82  ×63
12-09:  00000001 a2593664  ×192
        00000001 a2593af9  ×34
        00000001 a2593f8e  ×24
```

前 4 字节 `00000001` 恒定（版本），后 4 字节随窗口变化（时间戳高位）。

### 5.6 无法复刻的部分

seg0[9:] 与 seg2 是 **TuringShield SDK 的加密输出**：

- native 模块 `turing_sdk.node` + `TuringShieldSDK.dll`
- 算法未公开
- 插件只能生成结构合法的合成密文

---

## 6. 5 分钟轮换机制

### 6.1 核心发现

293 个 token 实例按内嵌时间戳分组，形成 **8 个窗口**：

```
13:11:06.694            ← 192 次请求
13:16:06.933  +300.239s ← 34 次
13:21:07.131  +300.198s ← 24 次
13:26:07.288  +300.157s ← 8 次
13:31:07.436  +300.148s ← 14 次
13:36:07.597  +300.161s ← 7 次
13:41:07.747  +300.150s ← 9 次
13:46:07.817  +300.070s ← 5 次
```

**间隔恒为 300 秒**（300.07–300.24s，抖动来自采样时刻）。

### 6.2 窗口内完全一致

同一时间戳（13:11:06.694）下：

- **192 次请求的 seg0 字节完全相同**（1 种取值）
- 换句话说：token 是**进程级单例**，5 分钟内复用

### 6.3 跨窗口完全重生成

相邻窗口比对：

```
seg0 长度:    533  vs  537
[0:9] 相同?   False（时间戳不同）
[9:]  相同?   False
[9:]  差异:   522/524 字节不同
```

**不只是改时间戳，整个加密体重新生成。**

### 6.4 轮换模型

```
window = floor(unix_ms / 300000)
token  = mint(seed, window)     // 窗口内幂等，跨窗口变化
```

这正是 TuringShield SDK 的刷新周期。

---

## 7. 与 CLIProxyAPI 的会话传递

### 7.1 源码核实

**CLIProxyAPI 侧**（`router-for-me/CLIProxyAPI`）：

```go
// internal/api/server_routes.go:398-400
selectionHeaders := c.Request.Header.Clone()
if sessionID := strings.TrimSpace(routing.ID); sessionID != "" {
    selectionHeaders.Set("X-Session-ID", sessionID)
}

// internal/pluginhost/adapters_executors.go:1892
Headers: cloneHeader(opts.Headers)   // 原样透传给插件
```

```go
// sdk/pluginapi/types.go:1397
type ExecutorRequest struct {
    ...
    Headers http.Header   // 无 json tag → 线格式 key 为 "Headers"
    ...
}
```

**配置文档**（`internal/config/config_types.go:820`）明确写着：

> Explicit Claude Code, Codex, OpenCode, pi, and generic (**X-Session-ID**) session headers

即 `X-Session-ID` 是 CPA 的通用会话头。

### 7.2 完整传递链

```
Agent 客户端
  ↓  X-Session-ID: <agent-session>
CLIProxyAPI  (server_routes.go 注入 / 透传 Headers)
  ↓  ExecutorRequest.Headers = {"X-Session-ID": ["..."]}
插件  executorRequest.Headers
  ↓  sessionIDFromHeaders()
wb_cn.SpecChatWithSession(sessionID)
  ↓  traceKey = sessionID
wbSessionIDs(traceKey)  →  trace / parent / conv-request-id
```

### 7.3 映射规则

| 场景 | traceKey |
|---|---|
| 有 `X-Session-ID` | Agent 会话 ID |
| 无 `X-Session-ID`，有 `conversation_id` | 会话 ID |
| 都没有 | 新建 UUIDv7 |

`X-Conversation-Id` 仍用 body 的 `conversation_id`，与 traceKey 解耦。

### 7.4 实测验证

```
session=agent-XYZ  trace=9d76847d8b64c12cbd74cc4847036fdd  parent=171fee0b975b2f1a  span=9305ae54a2876d67
session=agent-XYZ  trace=9d76847d8b64c12cbd74cc4847036fdd  parent=171fee0b975b2f1a  span=63b4d7a48ef6dac2
session=agent-ABC  trace=802b698faee645fc0ec5768ebc00cff2  parent=3a20b61a6ba1b695  span=7e9fd29d63218623
```

同会话 trace/parent 复用、span 变化；跨会话三者全变。

---

## 8. IDE（CodeBuddy CN）差异

### 8.1 与 WorkBuddy 的对照

| 维度 | WorkBuddy | CodeBuddy IDE |
|---|---|---|
| 端点 | `www.workbuddy.cn` | `copilot.tencent.com` |
| UA | `WorkBuddy/5.12.3 … CLI/2.181.0` | `CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0-…` |
| 头数量 | 30 | **38** |
| `X-Domain` | `www.workbuddy.cn` | `www.codebuddy.cn` |
| `X-Ide-Type` | `WorkBuddy` | `CodeBuddyIDE` |
| `baggage` | 无 | **有** |
| `X-Stainless-*` | 无（被 transport 剥离） | **有 6 个**（node v26.3.0 / SDK 7.39.0） |
| `X-Userinfo` | 无 | **有**（base64 JSON） |
| `X-Auth-Method` | 无 | **有**（bearer） |
| `X-Agent-Core` | 无 | **有**（agent-cli） |
| `X-Feature-Module` | 无 | 有（空值也发） |

### 8.2 IDE 的 trace 结构

单样本实录（`docs/codebuddy-cn-capture-report.md:112-132`）：

```http
b3:                aad3093829741e07b35967ab30ca3715-abd6876c04d091d3-1-604398c21472ec36
traceparent:       00-aad3093829741e07b35967ab30ca3715-abd6876c04d091d3-01
x-b3-traceid:      aad3093829741e07b35967ab30ca3715
x-b3-spanid:       abd6876c04d091d3
x-b3-parentspanid: 604398c21472ec36
baggage:           x-agent-intent=craft,codebuddy.session_id=26daa704-…,codebuddy.conversation_request_id=01a254e2…
```

**结构完全同构于 WorkBuddy**（trace 32 / span 16 / parent 16，b3 与 traceparent 同源派生）。

**独有**：`baggage` 头携带 `codebuddy.session_id`——IDE 把会话 ID 显式放在 baggage 里。

### 8.3 未验证项

IDE 抓包样本为 `cap/codebuddy.jsonl`（107 条），但**原始 ndjson 未保存在当前工作区**——现有 `.wb-analysis/` 中只有 WorkBuddy 流量。

因此以下**未做多请求验证**，仅基于单样本推断：

- IDE 的 trace/parent 是否也按会话复用
- IDE 的 device-token 是否同为 5 分钟轮换

**建议**：重新抓一次 IDE 流量（至少 2 个会话、每个 5+ 请求）再下结论。

---

## 9. 插件对齐状态与遗留

### 9.1 已对齐（v3.0.28 – v3.0.30）

| 项 | 状态 |
|---|---|
| `X-Domain` 用模型域而非登录域 | ✅ |
| trace 32hex 随机（非 UUIDv7） | ✅ |
| parent 16hex / span 16hex | ✅ |
| trace/parent 会话级（经 `X-Session-ID`） | ✅ |
| `conv-request-id` 会话级 | ✅ |
| `request-id ≡ message-id` | ✅ |
| 新会话 `conversation-id` 用 UUIDv7 | ✅ |
| `X-Agent-Purpose` 区分 `conversation_topic` | ✅ |
| device-token seg0/seg2 段长（533/537/541、352） | ✅ |
| device-token 5 分钟轮换（窗口内稳定） | ✅ |
| gzip 压缩 | ✅ |

### 9.2 仍是合成值

| 项 | 说明 |
|---|---|
| device-token 密文体 | TuringShield 加密，无法复刻 |
| trace 随机源 | 服务端无法验证来源，只需格式与生命周期一致 |

### 9.3 IDE 待办

| # | 项 | 状态 |
|---|---|---|
| 1 | IDE 接入 `X-Session-ID` 会话级 trace | ⬜ 待抓包确认后实施 |
| 2 | IDE 的 `baggage` 头是否需携带 `session_id` | ⬜ 需确认 |
| 3 | IDE device-token 轮换周期 | ⬜ 未验证 |

---

## 10. 复现命令

```bash
# 解码 UUIDv7 时间戳
python -c "import datetime;print(datetime.datetime.fromtimestamp(int('01a2593664c6',16)/1000))"

# 拆分 device-token
python -c "
import base64
t=open('token.txt').read().strip()
p=t[3:].split('#')
print('seg0',len(base64.b64decode(p[0]+'='*(-len(p[0])%4))))
print('seg1',repr(p[1]))
print('seg2',len(base64.b64decode(p[2]+'='*(-len(p[2])%4))))"

# 抓包
cd .wb-analysis && WB_CAP_DIR=capture_v3 mitmdump -p 8080 -s capture_full.py
```

---

## 11. 数据可信度

| 项 | 数值 |
|---|---|
| 总请求 | 1723 条（三轮） |
| chat/completions | 72 条 |
| device-token 实例 | 436 个 |
| token 窗口 | 8 个（覆盖 40 分钟） |
| 单会话最长序列 | 45 请求 |
| 时间戳验证 | 全部自洽 |
| IDE 样本 | 单样本（报告引用，原始数据缺失） |
