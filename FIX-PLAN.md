# WorkBuddy 插件 V3 修复方案

配套 `CODE-REVIEW.md`。每条按「改哪个文件 + 补丁代码 + 验证」给出，可直接落地。按报告优先级排序。补丁均基于复审当日（2026-12-03）代码。

落地顺序建议：**#1 → #2 → #3 → #5 → #6 → #7 → #11/#12 → 其余**。每条独立可提交，互不阻塞。

> **定性说明（root↔v3 diff 后修正）**：#1、#10、#25（泄漏面）是 **v3 相对 root 旧版的真退化**（root 做得更好）；#3、#5、#2 是 **v3 新增机制里的缺陷**（root 无对应物，谈不上退化）；#6、#7、#11、#12 是 **root 同源缺陷**（root 旧版就有，v3 移植带过来，但仍要修）。修复补丁不变，定性只影响优先级与归属判断。

---

## #1 高危 — brotli / deflate 解码回退缺失（对齐 root 旧版）

### 1.1 引入解码依赖

```bash
cd v3
go get github.com/andybalholm/brotli@latest
```

### 1.2 `engine/engine.go` — 重写 `decodeResponseBody`（对齐 root 旧版 `decompressHTTPResponse`）

替换 143-157 行。**以 root 旧版 `executor.go:653-687 decompressHTTPResponse` 为权威映射**（该实现是线上验证过的），不要自行发明编码→解码器对应关系：

| Content-Encoding | 解码器 | 说明 |
|---|---|---|
| `gzip` | `gzip.NewReader` | |
| `deflate` | `zlib.NewReader` | HTTP deflate = zlib-wrapped |
| `br` | `brotli.NewReader` | |
| `compress` | **不解，原样返回** | Chromium 指纹里的 `compress`，root 也不解 |
| 未知 | 原样返回（静默回落） | 与 root 行为一致，避免把不认识的编码当错误 |

```go
import (
	"compress/gzip"
	"compress/zlib"
	"github.com/andybalholm/brotli"
	// ... 其余现有 import
)

// decodeResponseBody 按 Content-Encoding 透明解码（对齐 root 旧版
// decompressHTTPResponse 的映射）。显式 Accept-Encoding 的产品由本函数还原；
// 未识别编码（含 compress）按 root 行为静默回落原 body，不报错。
func decodeResponseBody(resp *http.Response) (io.Reader, error) {
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if encoding == "" {
		return resp.Body, nil
	}
	switch encoding {
	case "gzip":
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("decode gzip response: %w", err)
		}
		return zr, nil
	case "deflate":
		zr, err := zlib.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("decode deflate response: %w", err)
		}
		return zr, nil
	case "br":
		return brotli.NewReader(resp.Body), nil
	default:
		// compress / 未知编码：对齐 root，原样返回不报错。
		return resp.Body, nil
	}
}
```

> 依赖：`go get github.com/andybalholm/brotli`（root 模块已用 v1.0.6，v3 可用同版本）。

> 注意：`OpenStream`（engine.go:221）`decBody, _ := decodeResponseBody(resp)` 现在会在 gzip/deflate 初始化失败时返回 error，**必须接住**，否则流式照样吞错。改法见 1.3。

### 1.3 `engine/engine.go` — OpenStream 接住 decode 错误

`:221` 改为：

```go
	decBody, derr := decodeResponseBody(resp)
	if derr != nil {
		_ = resp.Body.Close()
		<-e.globalSem
		<-b.sem
		return nil, fmt.Errorf("stream decode init: %w", derr)
	}
```

`:212`（错误分支读 body）同理把 `_` 换成显式处理或保留 `_`（错误分支只是取错误提示，可放宽）。

### 1.4 ~~指纹一致性~~（撤回）

> 本条作废。三产品（workbuddy desktop / vscode / ide）是相互独立的客户端，`Accept-Encoding` 差异是**从官方客户端抓包得到的真实指纹**（root 旧版 `client_identity.go:622-627` vscode 无 compress、`:706` desktop 有 compress，两套本就不同）。**不一致才是对的**，统一反而破坏指纹。保持现状不改，只需补上 #1 的解码能力即可。

### 1.5 验证

```bash
# 单测：造 gzip / br / deflate / 未知编码四种响应，断言 Do 返回正确字节或明确 error
go test ./engine/ -run TestDecodeResponseBody -v
# 端到端：对真实 wb_cn 账号发一次非流式 chat，确认不再透传二进制
go build ./... && go test ./... 
```

---

## #2 高危 — 凭证文档跨字段丢失更新（统一 per-file 写锁）

### 2.1 `hostauth/hostauth.go` — 加 per-name 文档锁

在文件顶部新增（与现有 `sync` import 复用）：

```go
// docLocks 按 auth 文件名串行化「整文档 read-modify-write」。所有 GetAuth→改
// map→SaveAuth 的写者必须在同一文件锁内完成，否则后写覆盖先写丢更新。
var (
	docLocksMu sync.Mutex
	docLocks   = map[string]*sync.Mutex{}
)

// DocLock 返回给定 auth 文件名（SaveAuth 的 name 参数）的写锁。
func DocLock(name string) *sync.Mutex {
	name = strings.TrimSpace(name)
	docLocksMu.Lock()
	defer docLocksMu.Unlock()
	m := docLocks[name]
	if m == nil {
		m = &sync.Mutex{}
		docLocks[name] = m
	}
	return m
}
```

> 注意泄漏：docLocks 也是无界 map。随 #23 一起加清扫（见 #23 修复）。

### 2.2 统一封装 RMW helper

新增（可放 `hostauth/hostauth.go` 或新文件 `hostauth/rmw.go`）：

```go
// MutateAuthDoc 在 per-name 锁内完成 load→mutate→save 的原子整文档更新。
// mutate 拿到解析后的 doc map，返回是否要写回。
func MutateAuthDoc(authIndex string, mutate func(doc map[string]json.RawMessage) bool) error {
	raw, resp, err := GetAuth(authIndex)
	if err != nil {
		return err
	}
	lock := DocLock(resp.Name)
	lock.Lock()
	defer lock.Unlock()
	// 锁内重读，观察到锁外等待期间其它写者的改动
	raw, resp, err = GetAuth(authIndex)
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return fmt.Errorf("invalid auth doc")
	}
	if !mutate(doc) {
		return nil
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return SaveAuth(resp.Name, out)
}
```

### 2.3 替换全部写者

- `feature/account/account.go` `HandleAccountDisabled`(:349)、`HandleAccountProxy`(:376)、`HandleAccountProduct`(:479)：改为调 `hostauth.MutateAuthDoc(req.AuthIndex, func(doc){ ...; return true })`，删原有 GetAuth/SaveAuth。
- `feature/schedule/tokenquota.go` `HandleTokenQuotaSet`(:148)、`HandleTokenQuotaReset`(:189)：同样走 MutateAuthDoc；保留 `quotaMu` 但范围缩小（只护 quota 结构），文件写交给统一锁。
- `feature/schedule/quota_persist.go` `persistQuota`：走 MutateAuthDoc（按 name 定位的循环改成按 authIndex 定位）。
- `internal/checkin.go` `RecordCheckin`(:396)：走 MutateAuthDoc。
- `internal/scheduling.go` `ApplySmartSchedulingFor`(:151)：删 `schedWriteMu` 文件写部分，改 MutateAuthDoc（保留节流 map）。
- `runners.go` `RefreshCredentialLocked`(:93)：文件写段（`GetAuth`+`SaveAuth`）改在 `DocLock` 内，或直接调 MutateAuthDoc 写回 `acc.Raw`。

> 关键：**所有写者必须走同一把 `DocLock(name)`**，否则锁不互斥等于没锁。`AuthRefreshLock(authID)` 保留护「refresh 单次 token 消费」语义，但文件写部分并入 DocLock。

### 2.4 验证

```bash
# 并发压测：100 goroutine 同时对同一账号跑 usage.handle + 改 proxy + checkin，
# 最终读回文档断言 quota 累加值 == 预期且 proxy 字段保留
go test -race ./... -run TestConcurrentAuthDocWrites -v
```

---

## #3 中危 — 双引擎单例合并

### 3.1 删 `runtime.go` 的重复单例

把 `runtime.go` 改成只保留 core 注册（删 `eng`/`info` 两个变量与 engine/infoengine import）：

```go
package main

import (
	// Register the three cores (their init() calls core.Register).
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
)
```

### 3.2 executor 改用 internal.Eng

`executor.go:88`、`:280`：
- `eng.Do(...)` → `internal.Eng.Do(...)`
- `eng.OpenStream(...)` → `internal.Eng.OpenStream(...)`

删除 executor.go 顶部对 `engine` 包的引用（如果不再用 `engine.RequestSpec` 类型则需保留 type import；这里 `spec` 是 `*engine.RequestSpec`，保留 import 即可，只改调用点）。同时删 `runtime.go` 后 main 包不再有自己的 eng。

> 副产物：`info` 死单例随 runtime.go 删除一并消失。

### 3.3 验证

```bash
grep -rn 'eng\.Do\|eng\.OpenStream' executor.go   # 应无输出
go build ./... && go vet ./... && go test -race ./...
```

---

## #4 中危 — HostCall 单锁（分锁 + 流 emit 异步）

### 4.1 `shared/hostrpc.go` — stream.emit 走独立通道

```go
var (
	hostCallMu     sync.Mutex   // 常规 host RPC 串行
	streamEmitMu   sync.Mutex   // host.stream.emit 高频专用
	injectedHostCall HostCallFn
)

// HostCall：常规 RPC（auth/log/config 等）。
func HostCall(method string, request []byte) ([]byte, error) {
	if injectedHostCall == nil { return nil, fmt.Errorf("host API unavailable") }
	hostCallMu.Lock(); defer hostCallMu.Unlock()
	return injectedHostCall(method, request)
}

// HostCallStreamEmit：流式帧下发，与常规 RPC 分锁，避免互相排队。
func HostCallStreamEmit(request []byte) ([]byte, error) {
	if injectedHostCall == nil { return nil, fmt.Errorf("host API unavailable") }
	streamEmitMu.Lock(); defer streamEmitMu.Unlock()
	return injectedHostCall("host.stream.emit", request)
}
```

`executor.go:344 emitHostStream` 改调 `shared.HostCallStreamEmit(...)`（去掉 method 参数，函数内固定）。`closeHostStream` 的 `host.stream.close` 可同样分锁或走常规。

> 重入死锁：分锁只能缓解吞吐，不能消除「host 在 call 内同步回调插件」的死锁。需确认 host 契约保证不回调；若不能，流 emit 改异步队列 + 单写 goroutine（骨架：`chan []byte` + 一个 drain goroutine 串行调 host）。

### 4.2 验证

```bash
# 并发 8 路流式会话，观察 emit 不再全局排队；go test -race 无数据竞争
```

---

## #5 中危 — RefreshToken 全部走 RefreshCredentialLocked

### 5.1 `feature/health/health.go:200`

`HandleAccountRenew` 当前裸调 `core.Dispatch(sa.Provider).RefreshToken(sa)` 后自行 `GetAuth`+`SaveAuth`。改为：

```go
	c := core.Dispatch(sa.Provider)
	fresh := internal.RefreshCredentialLocked(c, e.AuthIndex, sa)
	if fresh == nil {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "error": "refresh failed"})
	}
	internal.Info.Invalidate(fresh)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "message": "已续期", "auth_index": e.AuthIndex})
```

（`RefreshCredentialLocked` 内部已做 per-auth 锁 + 双检 + 持久化 + 失败日志，删本地 GetAuth/SaveAuth。）

### 5.2 `feature/oauth/oauth.go:181`（auth.refresh ABI）

`HandleAuthRefresh` 是 ABI 层，host 期望返回**新的 StorageJSON**；它用 `req.StorageJSON` 解析出的临时 Account，且可能**还没有持久 auth 文件**（登录前刷新）。此场景不能走 RefreshCredentialLocked（它依赖 host.auth.get/save）。

**保留裸刷但加互斥**：至少与请求路径的自动刷新互斥，避免并发消耗单次 token。用 `internal.AuthRefreshLock(authID)` 包住：

```go
	c := core.Dispatch(prov)
	acc, err := c.ParseCredential(req.StorageJSON)
	if err != nil { return nil, err }
	lock := internal.AuthRefreshLock(internal.ResolveAuthIndex(req.AuthProvider)) // 或用一个稳定的 credential key
	lock.Lock()
	defer lock.Unlock()
	// 锁内重读持久凭证做双检（若有 auth 文件）；无文件则直接刷
	if err := c.RefreshToken(acc); err != nil {
		return shared.UpstreamErr(401, 0, err.Error()), nil
	}
	return shared.OK(authData{Provider: string(prov), StorageJSON: acc.Raw})
```

> 关键：**双检**。锁内若已有持久凭证且 token 已刷新，直接返回持久凭证，避免重复消费单次 refresh_token。

### 5.3 验证

```bash
# 并发「手动 renew + 请求触发自动刷新」CA 账号，断言 refresh_token 只被消费一次
```

---

## #6 中危 — shutdown 停 ticker

### 6.1 `feature/activity/autoclaim.go` — 给 ticker/AfterFunc 存 cancel

```go
var (
	schedOnce      sync.Once
	schedCancel    = make(chan struct{}) // 关停信号
)

func StartSchedulers() {
	schedOnce.Do(func() {
		go func() {
			time.Sleep(5 * time.Second)
			runSTSRefreshTick(time.Now())
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case now := <-ticker.C:
					runAutoClaimTick(now); runSTSRefreshTick(now)
				case <-schedCancel:
					return
				}
			}
		}()
		// 15s / 2.5s 两个 goroutine 同样加 select{case <-schedCancel}
	})
}

// StopSchedulers 在插件 shutdown 时停掉全部后台 ticker（幂等）。
func StopSchedulers() {
	select { case <-schedCancel: default: close(schedCancel) }
}
```

### 6.2 `plugin_abi.go:106`

```go
func cliproxyPluginShutdown() { activity.StopSchedulers() }
```

`codearts/oauth.go:98` 的 `time.AfterFunc` 返回值存入 session 或全局，shutdown 时 `timer.Stop()`（或让 AfterFunc 回调先检查一个 shutdown flag）。

### 6.3 验证

```bash
# init → shutdown → init 两次，确认无重复 ticker / 端口不重复占用
```

---

## #7 中危 — CA chat_id 绑定会话而非内容

### 7.1 `core/codearts/build.go` `deriveChatID`

给函数加命名空间参数（调用点 `:59` 传 `acc.UID`）：

```go
// deriveChatID 以账号 uid 做命名空间，混合首条 user 文本，避免不同账号同首问
// 撞同一 chat_id（触发 CA 并发会话上限 / prompt 缓存串味）。
func deriveChatID(msgs []any, uid string) string {
	seed := "codearts|" + strings.TrimSpace(uid) + "|"
	for _, it := range msgs {
		m, ok := it.(map[string]any)
		if !ok || shared.Str(m["role"]) != "user" { continue }
		if text, ok := m["content"].(string); ok && text != "" {
			return shared.Sha256Hex([]byte(seed + text))[:32]
		}
		if parts, ok := m["content"].([]any); ok {
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok {
					if t := shared.Str(pm["text"]); t != "" {
						return shared.Sha256Hex([]byte(seed + t))[:32]
					}
				}
			}
		}
	}
	return shared.RandomHex(16)
}
```

`:59` `chatID := deriveChatID(msgs)` → `chatID := deriveChatID(msgs, acc.UID)`。

> 更进一步（可选）：要真正按「会话」隔离，需要把会话实例 id 也混入。当前 OpenAI chat 请求无显式会话 id，uid 命名空间已消除跨账号撞库，同账号同首问仍会命中缓存（这正是 prompt 缓存想要的）。

### 7.2 验证

```bash
# 两个不同 CA 账号发同一首问，断言 chat_id 不同
```

---

## #8 中危 — 配额软闸门

属设计取舍。两个改进点（不改变软限语义）：

### 8.1 token 预估分语言

`feature/schedule/tokenquota.go:308` `estimate := int64(inputBytes/3 + 64)` 改按 UTF-8 字符数粗估：中文/日文 ~1 token/字，英文 ~4 字节/token。简单做法：

```go
// 粗估：非 ASCII 按 3 字节≈1 token（偏高），ASCII 按 4 字节≈1 token
ascii, nonASCII := 0, 0
for _, m := range obj.Messages { /* 统计 content 字节 */ }
estimate := int64(ascii/4+nonASCII/3+64)
```

### 8.2 文档化软限

在 README / tokenquota.go 注释明确「配额为**预估准入**的软上限，reasoning 实际用量可能超出，不保证硬截断」。

---

## #9 中危 — CA 回调校验 state + 严格 path

### 9.1 `core/codearts/oauth.go` `startCallback`(:112)

回调 URL 已带 state 到 authorize URL（`q.Set("ticket_id", ...)`，但 authorize 的回调参数里要有 state 回传）。改造 handler：

```go
handler := func(w http.ResponseWriter, r *http.Request) {
	// 严格路径：只接受 /oauth/callback，根路径不再兜底收 code
	if r.URL.Path != redirectPath {
		http.NotFound(w, r)
		return
	}
	// state 比对：Huawei 回跳会带 state（或把 ticket/state 编码进 redirect）。
	if got := r.URL.Query().Get("state"); got != "" && got != s.expectedState {
		http.Error(w, "state mismatch", http.StatusBadRequest)
		return
	}
	if code := r.URL.Query().Get("code"); code != "" {
		s.setCode(code)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<h2>CodeArts 授权成功</h2><p>请返回控制台。</p>`))
		return
	}
	_, _ = w.Write([]byte(`<h2>授权未完成</h2>`))
}
mux.HandleFunc(redirectPath, handler)  // 不再 mux.HandleFunc("/", handler)
```

oauthSession 增加 `expectedState string` 字段，在 `StartOAuth` 里用现有的 `state := randomHex(8)` 填充（当前 state 仅作 map key，未放入 authorize URL；需确认 Huawei 是否回传 state，若不回传则此校验改为「只校验 path + code 一次性消费」）。

### 9.2 验证

```bash
# 本机 curl "http://127.0.0.1:8788/?code=FAKE" 应 404；只有 /oauth/callback 且 state 匹配才受理
```

---

## #10 中危 — context 透传

### 10.1 engine 已支持 ctx，调用点改传真实 ctx

`engine.Do/OpenStream` 已接受 `ctx`，问题在调用点全用 `context.Background()`。逐点替换为传入的 context：

- **executor**：`routeExecutor` 没有入参 ctx（RPC 边界无 ctx）。改法：executor 用**带超时的 ctx** 兜底，而非 Background：

```go
// 非流式
ctx, cancel := context.WithTimeout(context.Background(), pickTimeout(spec.Timeout)+30*time.Second)
out, status, err := eng.Do(ctx, *spec)
cancel()
```

- **management 各 handler（account/health/model/checkin/growth）**：这些同步 handler 把 `context.Background()` 换成 `req` 带超时 ctx；若 host RPC 不传 ctx，用统一 `context.WithTimeout` 兜底。

> 根本方案需要 host RPC 传入 request context。短期：全部 `context.Background()` 网络调用包一层 `context.WithTimeout`，避免无限挂。

### 10.2 验证

```bash
# 客户端中途断开，观察上游请求是否随 ctx 取消（日志出现 context canceled）
```

---

## #11 中危（复审新增）— SSEDecoder 单行上限

### 11.1 `shared/sse.go` `SSEDecoder`

加单行/单事件上限：

```go
const maxSSELine = 8 << 20 // 8MB：单事件上限，防无换行响应无限缓冲

func SSEDecoder(r *bufio.Reader) ([]byte, error) {
	var data bytes.Buffer
	sawData := false
	lineBytes := 0
	for {
		line, err := r.ReadBytes('\n')
		lineBytes += len(line)
		if lineBytes > maxSSELine {
			return nil, fmt.Errorf("sse event exceeds %d bytes", maxSSELine)
		}
		// ... 其余逻辑不变
	}
}
```

> 注意：上限报错会让 stream 终止为 error（`stream.pump` 收到 `c.err`），符合「防 OOM」目标。

### 11.2 验证

```bash
# 造一个无换行、>8MB 的响应，断言 NextEvent 返回 error 而非挂起/OOM
```

---

## #12 中危（复审新增）— quota 预留 key 同源 + 主动清扫

### 12.1 key 同源

`feature/schedule/intercept.go:76-81`：当 `req.RequestID` 为空时**不要自造 key**（永不被 usage.handle 删）。两种改法选一：

**方案 A（推荐）**：`req.RequestID` 为空时**不预留**（没有可靠 id 就不预留，避免泄漏），并记录日志：

```go
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" {
		// 无可靠 id，无法与 usage.handle 对账，不预留（避免泄漏卡死）
		shared.Log("warn", "quota intercept: empty RequestID, skip reservation", nil)
		return shared.OK(RequestInterceptResponse{})
	}
```

**方案 B**：让 host 在 metadata 里保证传 RequestID（契约层修）。`req.RequestID` 必填。

### 12.2 主动清扫

`quotaPendingTokens` 目前惰性清理。加一个定期清扫（挂在 StartSchedulers 的 30s ticker 或独立 goroutine）：

```go
func SweepQuotaReservations(now time.Time) {
	quotaResMu.Lock(); defer quotaResMu.Unlock()
	for id, r := range quotaReservations {
		if r.ExpiresAt.Before(now) { delete(quotaReservations, id) }
	}
}
```

并在 `HandleInterceptAfter` 每次调用时顺手清（成本 O(n)，账号量级可接受）。

### 12.3 验证

```bash
# RequestID 为空的请求不再产生预留；过期预留在下一次调用被清
```

---

## #13–#27 低危（一行/小改）

| # | 文件：行 | 修复 |
|---|----------|------|
| 13 | account.go:72 / health.go:50 / growth.go:163 | `uid_masked` 真掩码：`maskUID(acc.UID)`（保留前 4 后 4，中间 `***`），或改名为 `uid`。 |
| 14 | account.go:531 / :514 | 解析失败返回 `(0,false)` 并**记录 warn**，UI 区分「未知」而非显示 0。 |
| 15 | hostauth.go:124-134 | provider 判定改为**精确匹配** `== "codearts"` 或读 credential 的 `type/provider` 字段，不子串模糊。 |
| 16 | helpers.go:143 / crypto.go:148 / growth.go:30 | `rand.Read` 错误处理：失败时返回错误或用 `crypto/rand` 强制（`rand.Read` 几乎不失败，但要 `panic`/`return err` 而非吞）。 |
| 17 | engine.go:150-152 | 见 #1（已一并修：gzip 失败返回 error）。 |
| 18 | count_tokens.go:11 | 真实估算：复用 `estimateTokenQuotaRequest` 的输入侧逻辑返回 `input_tokens`，别硬编码 0。 |
| 19 | growth.go:338 | `pathEscape` 改为 `url.PathEscape(s)`（import net/url）。 |
| 20 | executor.go:389-476 | **删除**死实现 `refreshLocks/authRefreshLock/refreshCredentialLocked/resolveAuthIndex`（与 internal/runners.go 重复且未用）。同时删 `core/wb_intl/types.go:15 ideVersion` 等未用常量。 |
| 21 | wb_intl/sanitize.go 头注释 / wb_cn/products.go:65 | 改注释「WorkBuddy CN」→「WorkBuddy Intl」；删 `productVertex` 空注释或补实现。 |
| 22 | welfare.go:83 / activity_aware.go:66 | 台账写入节流：攒 N 条或 T 秒批量落盘；`RunGlobalCreditTick` 拉长到 30s 或按 idle 跳过活跃拉取。 |
| 23 | runners.go:20 / executor.go:391 / request_status.go:24 / activity_aware.go:23 / checkin.go:52 / growth.go:47 / infoengine | 全部无界 map 加**定期清扫或 LRU/TTL 淘汰**。统一加一个 `sweep` 挂在 30s ticker。reqStatuses 去掉双 key（保留一种命名空间，lookup 用 ResolveAuthIndex 归一）。 |
| 24 | plugin_abi.go | ① `hostRPCCall` 调用前显式 `resp.ptr=nil; resp.len=0`；② `cliproxyPluginFree` 用与 CBytes 一致的释放（C.free 对应 malloc，确认 CBytes 底层一致即可，或注释说明）；③ `writeResponse` CBytes 失败返回非 0 错误码。 |
| 25 | engine/stream.go:52-92 | 重构 pump：复用**单个**解码 goroutine，Close 时通过关闭 resp.Body 使阻塞的 `ReadBytes` 返回 error，从而解码 goroutine 退出（而非泄漏）。 |
| 26 | health.go:91 | chatBody 改 `json.Marshal(map[string]any{"messages":..., "max_tokens":256})`，别字符串拼接。 |
| 27 | wb_cn/oauth.go:145 / wb_intl/oauth.go:145 | uid 别用 accessToken：优先用 account API 的 uid；拿不到时用 `StableUUID("wb", accessToken)` 之类的非明文派生（或直接留空让后续补）。 |

---

## 落地 checklist（建议提交粒度）

- [ ] PR1：#1 brotli/zlib 解码 + gzip 错误 + 指纹统一
- [ ] PR2：#2 统一 auth 文档写锁（MutateAuthDoc + 全部写者迁移）
- [ ] PR3：#3 合并双引擎单例 + #20 删死代码
- [ ] PR4：#5 RefreshCredentialLocked 全覆盖
- [ ] PR5：#6 shutdown 停 ticker + #25 stream goroutine 生命周期
- [ ] PR6：#7 chat_id 命名空间 + #9 CA 回调校验
- [ ] PR7：#11 SSE 上限 + #12 quota 预留 key 同源/清扫 + #8 预估
- [ ] PR8：#4 HostCall 分锁 + #10 ctx 兜底超时
- [ ] PR9：#13–#27 低危批量

每个 PR 独立 `go build ./... && go vet ./... && go test -race ./...` 验证。
