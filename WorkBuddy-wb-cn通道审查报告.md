# wb-cn 通道审查报告

> 审查对象：`core/wb_cn/`（2,758 行 Go）
> 基准：`WorkBuddy-抓包交叉验证报告.md` 的真实流量 + `WorkBuddy-模型请求身份识别分析.md`
> 结论：**结构与逻辑正确，但硬编码指纹值全面过时**。当前实现会被网关识别为非官方客户端。

---

## 0. 总体判定

| 维度 | 状态 | 说明 |
|---|---|---|
| 请求头结构 | ✅ 完整 | 字段覆盖度 100% |
| 头部命名 | ✅ 正确 | 大小写与官方一致 |
| 版本号常量 | ❌ **严重过时** | 差 3 个大版本 |
| UA 构造 | ⚠️ 格式对，值错 | 重复段正确 |
| Stainless 头 | ❌ **多设了不该有的** | 官方实测无 |
| device-token | ❌ **合成值不可用** | 服务端会拒 |
| gzip 压缩 | ❌ **官方实测未压缩** | 关键差异 |
| X-Device-Id-List | ⚠️ 从未发送 | 官方也不发（正确） |

**预计当前实现的实际表现**：请求能发出，但服务端大概率判定为旧版客户端或非官方，触发降级/限流。

---

## 1. 致命问题（必须修）

### 1.1 版本号差 3 个大版本

**代码**（`types.go:9`、`types.go:23`、`products.go:18`）：

```go
desktopUA              = "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0"
desktopClientVersionCN = "5.9.3"
dVerCN                 = "5.9.3"
```

**实测**（2026-12-07 抓包）：

```
User-Agent: WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0
X-IDE-Version: 5.12.3
X-Client-Version: 5.12.3
```

**问题**：

| 项 | 代码 | 实测 | 差异 |
|---|---|---|---|
| WorkBuddy 版本 | 5.9.3 | **5.12.3** | 3 个 minor |
| CLI 版本 | 2.165.0 | **2.181.0** | 16 个 patch |

**影响**：`X-IDE-Version: 5.9.3` 会暴露这是老客户端。服务端可按版本做能力降级（老版本可能不支持某些模型）。

**修复**：

```go
// types.go
desktopUA              = "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"
desktopClientVersionCN = "5.12.3"

// products.go
dVerCN = "5.12.3"
cliVersionCN = "2.181.0"
```

### 1.2 device-token 合成分支不可用

**代码**（`identity.go:103-124`）：

```go
func wbSyntheticDeviceToken(seed string) string {
	const seg0Len = 500
	const seg2Len = 354
	// SHA256 派生出随机字节，base64 拼接
	return "v3:" + seg0 + "#0#" + seg2
}
```

**问题**：

1. **格式对，内容假**。实测 token 的 seg0 开头必须是：
   ```
   00 00 00 01           ← 4 字节版本号
   <6 字节时间戳>        ← 服务端写入
   <XXTEA 密文>          ← SHA256 哈希后的设备信息
   ```
   合成值从第 0 字节就是随机数据，**没有 `00000001` 头，也没有合法时间戳**。

2. **服务端可验签**。seg2 是服务端签名，合成值必然校验失败。

3. **长度不匹配**。实测：
   - seg0 解码后 **489 或 493 字节**（不是 500）
   - seg2 解码后 **352 或 368 字节**（不是 354）
   
   代码写死 500/354，连长度都对不上。

**当前代码的分支逻辑**（`identity.go:75-101`）：

```go
func wbDeviceToken(acc *core.Account, t credTokens) string {
	// ① 有导入的真实 token 且未被其他账号占用 → 用真实值
	// ② 同一账号复用 → 用真实值
	// ③ 被其他账号占用 → 合成假值  ← 问题在这里
}
```

**建议**：

```go
// 方案 A（推荐）：共享 token 时不发这个头，让服务端按"缺失"处理
if owner != uid {
    return ""   // 不发 X-Device-Token，比发假的更安全
}

// 方案 B：走本地 SDK 真实签发（需要 TuringShieldSDK.dll）
// 方案 C：接受当前合成值，但补齐格式头
```

**最低限度修复**（让合成值至少格式合法）：

```go
func wbSyntheticDeviceToken(seed string) string {
	// seg0: 4B 版本 + 6B 时间戳 + 487B 载荷 = 497
	var head [10]byte
	binary.BigEndian.PutUint32(head[0:4], 1)          // version = 1
	ms := uint64(time.Now().UnixMilli())
	head[4] = byte(ms >> 40); head[5] = byte(ms >> 32)
	head[6] = byte(ms >> 24); head[7] = byte(ms >> 16)
	head[8] = byte(ms >> 8);  head[9] = byte(ms)

	payload := expand("seg0", 487)                     // 497 - 10
	seg0 := append(head[:], payload...)

	// seg2: 352 或 368（16 字节对齐），随机选
	seg2Len := 352
	if ms%2 == 0 { seg2Len = 368 }
	seg2 := expand("seg2", seg2Len)

	return "v3:" + base64.StdEncoding.EncodeToString(seg0) +
	       "#0#" + base64.StdEncoding.EncodeToString(seg2)
}
```

> 但这只是"格式正确"，服务端验签仍会失败。**真正可用的只有导入的真实 token 或本地 SDK 签发**。

### 1.3 gzip 压缩与实测不符

**代码**（`core.go:150-155`）：

```go
gz, gerr := gzipBytes(raw)
h.Set("Content-Encoding", "gzip")
```

**实测**（抓包）：

```http
POST /v2/chat/completions
Content-Type: application/json
Accept: application/json
x-device-token: v3:...
```

**没有 `Content-Encoding: gzip`，也没有 `Content-Encoding` 头。**

而且 `VlmUpstream.send()` 里明确设置：

```js
n.set(`Accept-Encoding`, `identity`);
```

官方是**禁用压缩**保流式实时性。

**影响**：服务端看到 `Content-Encoding: gzip` 可能直接判为异常（官方客户端不这么做）。

**修复**：去掉 gzip，直接发 JSON。

---

## 2. 重要问题（建议修）

### 2.1 Stainless 头是多余字段

**代码**（`identity.go:135-146`）：

```go
func applyWBStainless(h http.Header, includeTimeout bool) {
	h.Set("X-Stainless-Lang", "js")
	h.Set("X-Stainless-Package-Version", openAISDKPackageVersion)
	...
}
```

**实测**：真实请求里**没有任何 `X-Stainless-*` 头**。

```
实测请求头（22 个）：
accept, content-type, x-conversation-id, x-agent-purpose, x-agent-intent,
x-agent-runtime, x-client-version, x-client-platform, x-client-product,
x-private-data, x-ide-name, x-ide-type, x-ide-version, x-domain,
x-user-id, x-device-token, x-request-id, x-conversation-message-id,
x-conversation-request-id, traceparent, b3, x-b3-*, x-trace-id,
x-product, user-agent, authorization
```

**结论**：`X-Stainless-*` 是 OpenAI 官方 SDK 的特征，但 WorkBuddy 客户端**不透传**这些头（SDK 内部拦截器处理掉了）。

**修复**：默认分支（prodWorkBuddy）**删除 `applyWBStainless` 调用**。

### 2.2 缺失 `X-Client-*` 系列

**实测**（每个请求都有）：

```
x-client-version:  5.12.3
x-client-platform: windows
x-client-product:  WorkBuddy
```

**代码**：`chatHeaders` 里**完全没有**这三个头。

**这是最容易露馅的地方**——官方客户端 100% 携带，缺失即被标记。

**修复**：在所有分支加：

```go
h.Set("X-Client-Version", desktopVersionCN())
h.Set("X-Client-Platform", "windows")
h.Set("X-Client-Product", "WorkBuddy")
```

### 2.3 `X-Request-ID` 与 `X-Conversation-Message-ID` 关系错误

**实测**：

```
x-request-id:              <UUIDV7>
x-conversation-message-id: <UUIDV7>
```

**两者完全相同。**

**代码**（`identity.go:318-319`）：

```go
h.Set("X-Conversation-Message-ID", messageID)
h.Set("X-Request-ID", messageID)     // ✅ 这里是对的
```

但 VSCode/IDE/CLI 分支写的是：

```go
h.Set("X-Request-ID", conversationRequestID)   // ❌ 应该也是 messageID
```

**修复**：统一为 `messageID`。

### 2.4 `X-Request-ID` 格式不是 UUID

**实测**：

```
x-request-id: <UUIDV7>
```

**这是 UUIDv7 去掉连字符的 32 位 hex**，开头 `<UUIDV7>` 是时间戳。

**代码**（`identity.go:33-39`）：

```go
func wbMessageID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)    // ❌ 纯随机，不是 v7
}
```

**问题**：纯随机 hex 没有时间戳前缀，服务端可检测"ID 不符合 v7 格式"。

**修复**：

```go
func wbMessageID() string {
	b := wbUUIDv7Bytes()          // 复用已有的 v7 逻辑
	return hex.EncodeToString(b[:])
}
```

### 2.5 `X-Agent-Purpose` 单一值

**实测**：

| 场景 | 值 |
|---|---|
| 主对话 | `conversation` |
| 标题生成 | `conversation_topic` |

**代码**：硬编码 `conversation`。功能上没错，但如果有辅助请求（标题生成）也走这条路，应该区分。

---

## 3. 正确的地方（保持）

### 3.1 UA 重复段 ✅

```go
desktopUA = "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0"
```

**格式完全正确**——`WorkBuddy/<v>` 重复两次是官方刻意特征。只需要改版本号。

### 3.2 trace 头族 ✅

```go
func applyWBTrace(h http.Header) {
	h.Set("X-Trace-ID", trace)
	h.Set("X-B3-TraceId", trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+trace+"-"+span+"-01")
	h.Set("b3", trace+"-"+span+"-1-"+parent)
	h.Set("X-B3-ParentSpanId", parent)
}
```

与实测完全一致。

### 3.3 不发 `X-Device-Id-List` ✅

**这是正确的**。实测 191 条请求中该头出现 0 次——Qimei36 走遥测 body，不走模型请求头。

### 3.4 企业账号跳过 device token ✅

```go
if enterpriseID == "" {
	h.Set("X-Device-Token", dt)
}
```

符合官方逻辑（企业账号走 SSO，不需要设备归因）。

### 3.5 共享 token 隔离逻辑 ✅

```go
deviceTokenOwner map[string]string
// 同一真实 token 被第二个账号使用时，不重复用
```

**思路正确**——避免多账号共用同一设备指纹导致关联。问题只在"合成值"的质量。

### 3.6 body 清洗 ✅

`normalizeChatRoles`（developer→system）、`normalizeToolChoice`（对象转字符串）、`sanitizeChatText`（清除 Claude Code / Codex CLI 身份）——这些都是必要的，逻辑清晰。

---

## 4. 逐项对照表

| 请求头 | 实测值 | 代码 | 判定 |
|---|---|---|---|
| `User-Agent` | `WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0` | `5.9.3 / 2.165.0` | ❌ 版本过时 |
| `X-IDE-Version` | `5.12.3` | `5.9.3` | ❌ |
| `X-IDE-Type` | `WorkBuddy` | `WorkBuddy` | ✅ |
| `X-IDE-Name` | `WorkBuddy` | `WorkBuddy` | ✅ |
| `X-Agent-Intent` | `craft` | `craft` | ✅ |
| `X-Agent-Purpose` | `conversation` | `conversation` | ✅ |
| `X-Agent-Runtime` | `local-agent` | `local-agent` | ✅ |
| `X-Product` | `SaaS` | `SaaS` | ✅ |
| `X-Private-Data` | `false` | `false` | ✅ |
| `x-codebuddy-request` | `1` | `1` | ✅ |
| `x-requested-with` | `XMLHttpRequest` | `XMLHttpRequest` | ✅ |
| `X-Domain` | `www.workbuddy.cn` | `www.workbuddy.cn` | ✅ |
| `X-User-Id` | UUID | `acc.UID` | ✅ |
| `X-Device-Token` | `v3:...` 1194字符 | 真实 or 合成 | ⚠️ 合成不可用 |
| `X-Conversation-ID` | UUIDv7 | `conv-<hex>` | ⚠️ 格式不符 |
| `X-Request-ID` | UUIDv7 无连字符 | 随机 hex | ❌ 非 v7 |
| `X-Conversation-Message-ID` | == request-id | == messageID | ✅ |
| `X-Conversation-Request-ID` | UUIDv7 | UUIDv7 | ✅ |
| `traceparent` | `00-<32>-<16>-01` | 同 | ✅ |
| `b3` | `<t>-<s>-1-<p>` | 同 | ✅ |
| `X-B3-*` | 全套 | 全套 | ✅ |
| `X-Trace-ID` | 32 hex | 32 hex | ✅ |
| `Content-Type` | `application/json` | `application/json` | ✅ |
| `Accept` | `application/json` | `application/json` | ✅ |
| `Accept-Encoding` | （无） | `gzip, compress, deflate, br` | ⚠️ 官方不发 |
| `Content-Encoding` | （无） | `gzip` | ❌ 官方不压缩 |
| `baggage` | （无） | 有 | ⚠️ 多余 |
| `caller_method` | （无） | `""` | ⚠️ 多余 |
| `acp-connection-id` | （无） | UUIDv7 | ⚠️ 多余 |
| **`X-Client-Version`** | `5.12.3` | **缺失** | ❌ **必须加** |
| **`X-Client-Platform`** | `windows` | **缺失** | ❌ **必须加** |
| **`X-Client-Product`** | `WorkBuddy` | **缺失** | ❌ **必须加** |
| `X-Stainless-*` | （无） | 5 个 | ❌ **必须删** |

---

## 5. 修复优先级

### P0（立即修，否则被识别）

```go
// 1. 版本号
types.go:   desktopUA = "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"
            desktopClientVersionCN = "5.12.3"
products.go: dVerCN = "5.12.3"; cliVersionCN = "2.181.0"

// 2. 补齐三个头（所有 chat 分支）
h.Set("X-Client-Version", desktopVersionCN())
h.Set("X-Client-Platform", "windows")
h.Set("X-Client-Product", "WorkBuddy")

// 3. 删除 Stainless（default 分支）
// applyWBStainless(h, false)  ← 删掉这行

// 4. 去掉 gzip
// core.go SpecChat 里删掉 gzipBytes + Content-Encoding
```

### P1（提升可信度）

```go
// 5. X-Request-ID 改用 UUIDv7
func wbMessageID() string {
	b := wbUUIDv7Bytes()
	return hex.EncodeToString(b[:])
}

// 6. X-Conversation-ID 用标准 UUID
conversationID = wbUUIDv7()   // 而不是 "conv-"+hex

// 7. device-token 合成值补齐格式头（至少 00000001 + 时间戳）
```

### P2（清理多余）

```go
// 8. 删除多余头
// - baggage
// - caller_method
// - acp-connection-id（模型请求不需要）
// - Accept-Encoding（官方不发）
```

---

## 6. 修复后的目标形态

```go
func chatHeaders(...) http.Header {
	h := http.Header{}
	// 基础
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	h.Set("User-Agent", "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0")

	// 客户端标识（新增）
	h.Set("X-Client-Version", "5.12.3")
	h.Set("X-Client-Platform", "windows")
	h.Set("X-Client-Product", "WorkBuddy")

	// 产品标识
	h.Set("X-Product", "SaaS")
	h.Set("X-IDE-Type", "WorkBuddy")
	h.Set("X-IDE-Name", "WorkBuddy")
	h.Set("X-IDE-Version", "5.12.3")
	h.Set("X-Domain", "www.workbuddy.cn")

	// Agent
	h.Set("X-Agent-Intent", "craft")
	h.Set("X-Agent-Purpose", "conversation")
	h.Set("X-Agent-Runtime", "local-agent")

	// 隐私
	h.Set("X-Private-Data", "false")
	h.Set("x-codebuddy-request", "1")
	h.Set("x-requested-with", "XMLHttpRequest")

	// 身份
	h.Set("X-User-Id", uid)
	h.Set("Authorization", "Bearer "+token)
	if dt := wbDeviceToken(acc, t); dt != "" {
		h.Set("X-Device-Token", dt)
	}

	// 会话（UUIDv7）
	h.Set("X-Conversation-ID", conversationID)
	h.Set("X-Conversation-Request-ID", conversationRequestID)
	h.Set("X-Conversation-Message-ID", messageID)
	h.Set("X-Request-ID", messageID)

	// trace
	applyWBTrace(h)

	// 不要：
	// - X-Stainless-*
	// - baggage
	// - caller_method
	// - acp-connection-id
	// - Accept-Encoding
	// - Content-Encoding
	return h
}
```

---

## 7. 验证方法

修复后，用同样的方法抓包对比：

```bash
# 1. 起 mitmproxy
mitmdump -p 8080 -s capture_wb.py

# 2. 让插件走代理（CPA 的 ProxyURL）

# 3. 对比字段
# 期望：除了 x-request-id/x-conversation-* 的随机值，
#       其余字段与官方逐字节一致
```

**验收标准**：

```
✅ 请求头数量：22 个（±3）
✅ 无 X-Stainless-*
✅ 无 Content-Encoding
✅ 有 X-Client-*
✅ 版本号 5.12.3
✅ UA 重复段存在
✅ X-Request-ID 是 32 位 hex 且开头是时间戳
```

---

## 8. 一句话总结

**结构设计是对的，常量全过时了。**

最关键的三个问题：
1. 版本号 5.9.3 → 5.12.3（差 3 个大版本）
2. 缺 `X-Client-*` 三件套（最容易露馅）
3. 多设 `X-Stainless-*` 和 gzip（官方不这么做）

device-token 的合成逻辑思路正确（避免共享），但合成值本身服务端验不过——建议改成"共享时不发"而不是"发假的"。

---

*审查依据：`WorkBuddy-抓包交叉验证报告.md`（191 条真实请求）、`WorkBuddy-模型请求身份识别分析.md`。*
