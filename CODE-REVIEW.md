# WorkBuddy 插件 V3 代码审查报告（逐文件复审版）

- **审查对象**：`v3/`（v3.0.0，c-shared 插件，host RPC 桥 + 三层架构）
- **审查日期**：2026-12-03（逐文件复审当日复跑基线）
- **审查范围**：`v3/` 下全部 **66 个**非测试 `.go` 源文件（**逐文件独立复审**，不依赖前轮结论重新建立判断）+ 测试代码扫描
- **审查方法**：逐文件通读 + 逐条 grep 复核行号与事实 + `go build` / `go vet` / `go test -race ./...` + 依赖 / 并发 / 生命周期 / 内存泄漏 / 边界面专项扫描
- **基线状态**（复审当日复跑）：`go build` / `go vet` / `go test -race ./...` 全绿；17 个包测试通过；无 TODO / FIXME / panic（非测试代码）

---

## 结论

逐文件复审确认原 2 个高危（brotli 解码回退缺失、凭证文档跨字段丢失更新）成立，**新增 2 个中危**（SSEDecoder 无上限缓冲 DoS 面、quota 预留泄漏不可恢复），并将原「预留泄漏」从低危并入中危主题「无界状态泄漏」。另发现一批**内存泄漏类低危**（5 个无界 map）与若干精度问题。

> **生产前必须修复 #1、#2；#3、#5 强烈建议同批修。**

### 定性三分：root 同源缺陷 vs v3 新增缺陷 vs v3 真退化

本轮把 v3 与 root 旧版（线上验证过的参照物）逐域 diff，纠正前两轮「全扣在 v3 头上」的定性偏差。三类定性直接影响修复策略：

| 类别 | 含义 | 涉及论断 |
|---|---|---|
| **root 同源缺陷** | root 旧版就有，v3 原样移植带过来；非 v3 引入，但仍要修 | #6 shutdown 空（root `main.go:185` 同）、#7 chat_id derive 无 uid（root `internal/ca/executor.go:806` 同）、#11 SSE 流式无上限（root `executor.go:243 ReadBytes` 同）、#12 quota key fallback（root `quota_runtime.go:197` 同） |
| **v3 新增缺陷** | v3 新增能力/抽象里产生的缺陷，root 没有该机制所以谈不上退化 | #3 双引擎单例（root 无 engine 抽象，每处新建 http.Client）、#5 RefreshCredentialLocked 不一致（root 无锁机制，v3 新增但 health/oauth 没走）、#2 文件锁不统一（root 完全无锁，v3 部分 quotaMu/ledgerMu 改善但不统一） |
| **v3 真退化** | root 做得更好，v3 退步了 | **#10 context 不传播**：root 主路径只用 3 处 `context.Background()` 且全是 `cli_sidecar.go` 的 `WithTimeout` 兜底，v3 却有 **16 处裸 `Background()`** —— root 更克制，v3 明显退化；**#1 brotli/deflate 解码**：root `decompressHTTPResponse` 已实现三种解码，v3 退化到只解 gzip；**#25 stream goroutine**：root `pumpExecutorStream` 是单 goroutine 同步循环（无泄漏面），v3 引入 per-event decoder goroutine 泄漏面（但同时 v3 加了 root 没有的 idle watchdog，属取舍） |

> **纠正说明**：前两轮把 #6/#7/#11/#12 错误定性为「v3 退化/缺陷」，实为 root 同源；#3/#5/#2 是 v3 新增机制里的缺陷（root 无对应物）；真正算 v3 退化的只有 **#1、#10、#25（部分）**。这直接改变 #10 的严重度——root 都做到了克制，v3 没有理由不做到。

**生产前必须修复 #1、#2；#3、#5 强烈建议同批修。** 复审过程对每个论断按 `file:line` 重新 grep 验证，全部属实；标注「**复审新增**」者为本轮首报。

## 优先级总览

| # | 级别 | 问题 | 位置 |
|---|------|------|------|
| 1 | 高危 | 声明 `Accept-Encoding: br/deflate` 但引擎只解 gzip（相对 root 旧版 `decompressHTTPResponse` 的**功能回退**），压缩响应被当 JSON/透传给客户端 | `engine/engine.go:146` + `core/wb_cn/identity.go` / `core/wb_intl/identity.go` |
| 2 | 高危 | 凭证文档多处独立 read-modify-write 无共享锁，整文档 last-writer-wins 丢更新 | `feature/account/account.go` / `internal/scheduling.go` / `feature/schedule/*` / `internal/checkin.go` |
| 3 | 中危 | 进程内存在 **两套** engine + infoengine 单例，连接池/并发桶/缓存各自独立 | `runtime.go:16-17` vs `internal/globals.go:15-16` |
| 4 | 中危 | 全局 `HostCall` 单锁串行化所有 host RPC（含逐 chunk 流 emit），吞吐瓶颈 + 重入死锁面 | `shared/hostrpc.go:23` |
| 5 | 中危 | `RefreshToken` 调用不一致加锁，CA 单次 refresh_token 可被并发消费 | `feature/health/health.go:200`、`feature/oauth/oauth.go:181` vs `internal/runners.go:93` |
| 6 | 中危 | `cliproxyPluginShutdown` 空实现，3 个后台 ticker + AfterFunc 无停服钩子 | `plugin_abi.go:106`、`feature/activity/autoclaim.go:416` |
| 7 | 中危 | CA `deriveChatID` 由**首条 user 文本内容**派生，无 uid/会话命名空间 → 同首问同 chat_id → 并发上限/缓存串话 | `core/codearts/build.go:59,67` |
| 8 | 中危 | token 配额为软闸门，实际用量事后才记，单次超长输出可越限 | `feature/schedule/intercept.go` + `tokenquota.go` |
| 9 | 中危 | CA 本地回调 server 任意 path 收 `?code=`，不校验 state | `core/codearts/oauth.go:112` |
| 10 | 中危 | 全部网络调用用 `context.Background()`，客户端取消/流 Close 不传导到上游 | executor/health/growth 等 16 处 |
| 11 | 中危 **复审新增** | `SSEDecoder` 单行 `ReadBytes('\n')` 无上限缓冲 → 恶意/异常上游可无换行响应无限占用内存 | `shared/sse.go:13-47` |
| 12 | 中危 **复审新增** | `quotaReservations` 泄漏：RequestID 空时预留用 `quota-<ts>` key 永不删；且失败/终止请求不回填，预留滞留 15min 永久限额 | `feature/schedule/intercept.go:76-111` |
| 13–25 | 低危 | 见「低危 / 健壮性清单」（含 5 个无界 map 泄漏） | — |

---

## 高危 1 — brotli 响应永远解不开

复核验证（`grep`）：
- `core/wb_cn/identity.go:248`：`br, gzip, deflate`（vscode）
- `core/wb_cn/identity.go:304`：`gzip, compress, deflate, br`（desktop）
- `core/wb_intl/identity.go:218,264`：同上
- `engine/engine.go:148` `case "gzip"`、`:154` `default: return resp.Body` —— 只解 gzip
- `engine/engine.go:269` `DisableCompression: true`（注释说明自己管编码）
- 全仓 `grep brotli` **无任何 Go 引用**；v3 `go.mod` 零 require

> **复审撤回（指纹不一致那条）**：初判「三产品 `Accept-Encoding` 不一致是指纹破绽」**为误判，撤回**。三产品（workbuddy desktop / vscode / ide）是相互独立的客户端，编码集差异是**从官方客户端抓包得到的真实指纹**（root 旧版 `client_identity.go:622-627` vscode 无 compress、`:706` desktop 有 compress，两套本就不同）。**不一致才是对的**，保持现状不改。
>
> **真正的 bug 是解码退化**：root 旧版 `executor.go:653-687 decompressHTTPResponse` 已实现 gzip/deflate(=zlib)/br 三种解码，v3 `engine.go` 退化到只解 gzip —— 这是相对旧版的**功能回退**，才是 #1 的本体。

后果：chat 带 `br` → 上游按 br 回 → 引擎不解 → JSON 崩 / SSE 空流 / 原始 brotli 字节透传客户端；`deflate` 同样未解（root 旧版能解，v3 丢了）。

**修复**：以 root 旧版 `decompressHTTPResponse` 为权威映射补回解码——`gzip`→gzip、`deflate`→zlib、`br`→brotli；`compress` 与未知编码按 root 行为**静默回落原 body**（root 也不解 compress）。不要自行发明编码映射。另：`gzip/deflate` 初始化失败时（engine.go:150-152）应返回 error，不再静默回落 raw。

---

## 高危 2 — 凭证文档跨字段丢失更新（root 完全无锁，v3 部分改善但不统一）

`host.auth.get` → 改 map → `host.auth.save` 是整文档 RMW。quota 路径有 `quotaMu`，**其他写路径没有同一把锁**。复核验证：

| 写者 | 位置 | 锁（grep 确认） |
|------|------|----|
| disabled / proxy / product | `account.go:349,376,479` | **无**（仅 `SaveAuth`） |
| 智能调度 priority / weight | `scheduling.go:151-214` | `schedWriteMu`（只护节流表，不护文件） |
| quota 落盘 | `quota_persist.go:12` | `quotaMu` |
| checkin 历史 | `internal/checkin.go:396-434` | **无**（仅 `SaveAuth`） |
| usage.handle 台账 | `intercept.go:134-159` → `persistQuota` | `ledgerMu` + `quotaMu` |
| token 刷新写回 | `runners.go:93 RefreshCredentialLocked` | `AuthRefreshLock(authID)`（命名空间与上述不同） |

多个写者各自 load 同一基线、各改自己那段、各自整文档回写 → **后写覆盖先写**，丢 quota 累加或用户刚改的 proxy。race 检测抓不到（跨调用逻辑竞态，读-改-写间隔非原子 host RPC）。

**修复**：为「按 name / auth_index 针对单个 auth 文档的整文档 RMW」建统一 per-file 锁（`GetAuth`/`SaveAuth` 配对加锁，或 `docMu map[string]*sync.Mutex`），把 `quotaMu`/`ledgerMu`/`schedWriteMu`/`AuthRefreshLock` 的文件写部分收敛过去。

---

## 中危 3 — 双引擎 + 双 infoengine 单例（**v3 新增缺陷**，root 无 engine 抽象）

复核验证：
- `runtime.go:16-17`：`eng = engine.New()`、`info = infoengine.New(eng)`（main 包）
- `internal/globals.go:15-16`：`Eng = engine.New()`、`Info = infoengine.New(Eng)`（internal 包）
- 使用点：executor 模型流量走 main 的 `eng`（executor.go:88,280）；管理/credits/models/health 走 `internal.Eng`/`internal.Info`。main 的 `info` 全仓零引用（死单例）。

> **复审佐证**：`runtime.go:13-14` 注释自称「eng = the single network layer」，但 feature 层实际用 `internal.Eng` —— 注释与事实自相矛盾。

后果：**两套连接池/并发桶**（每套 globalSem=256 + per-account 桶 16），一个 CA 账号可被两套各推 16 并发 → 更容易撞 CA「并发会话数已达上限(3)」→ 触发 #7 的 429 失败转移；**两套 infoengine 缓存**（`Invalidate` 只作用于一套）。

**修复**：只保留一套（internal 已被 feature 层依赖，executor 的 `eng` 改成 `internal.Eng`），删掉 `runtime.go` 的重复单例。

## 中危 4 — 全局 HostCall 单锁

`shared/hostrpc.go:23-28` 所有 host RPC 走 `hostCallMu` 全局串行。流式路径 `executor.go:323 pumpStream → :344 emitHostStream` 每帧一次 `host.stream.emit`。并发多路流式会话在锁上排队，尾延迟放大。普通 `sync.Mutex` 不可重入 —— 若 host 在 `call` 回调内同步再回调插件 method，直接死锁。

**修复**：把 `host.stream.emit` 这类高频调用与普通 host RPC 分锁；对重入风险确认 host 契约或改异步队列 + 单写 goroutine。

## 中危 5 — RefreshToken 锁不一致（CA 单次 token 致命；**v3 新增缺陷**，root 无锁机制）

CA refresh_token **单次有效**（`build.go:248`、`runners.go:118` 反复强调）。执行路径正确：`internal.RefreshCredentialLocked`（`runners.go:93-94`，per-auth lock + 双检）。复核验证两处裸调：
- `health.go:200`（手动续期）：**裸调** `core.Dispatch(sa.Provider).RefreshToken(sa)`
- `oauth.go:181`（auth.refresh）：**裸调** `c.RefreshToken(acc)`

并发「手动续期 + 请求触发自动刷新」把单次 refresh_token 消费两次 → 账号直接废。

**修复**：两处改走 `internal.RefreshCredentialLocked`。

## 中危 6 — 关停无钩子（**root 同源缺陷**）

`cliproxyPluginShutdown()`（plugin_abi.go:106）空实现。`StartSchedulers`（autoclaim.go:421/434/447）起 3 个 ticker（30s/15s/2.5s），`codearts/oauth.go:98` 还有 5min `AfterFunc`。host 同进程重载插件时旧 ticker 不停 → 重复调上游、反复占 8788 回调端口。

**修复**：每个 ticker/AfterFunc 存 cancel，shutdown 里 Stop。

## 中危 7 — CA chat_id 由内容派生（**root 同源缺陷**）

`core/codearts/build.go:59` `chatID := deriveChatID(msgs)`，`:60,61` 同写 `chat_id` 与 `prompt_cache_key`。`deriveChatID`（:67-88）取**第一条 user 消息文本**的 sha256 前 32 位，**无 uid/会话命名空间**；仅无 user 文本时回落 `RandomHex(16)`。后果：不同账号/用户同首问 → 同一 chat_id → 撞 CA「并发会话数已达上限(3)」（executor.go:114-127 已把 TM.00001041 翻译成 429 失败转移），prompt 缓存可能跨账号串味。

**修复**：chat_id 绑定**会话实例**（acc.UID + 会话 id + 随机），或至少把 acc.UID 混入 hash 做命名空间隔离。

## 中危 8 — 配额是软闸门

`estimateTokenQuotaRequest`（tokenquota.go:280-316）预估 + pending 预留，`HandleUsageRecord` 事后才把真实量记入。单次超长输出（reasoning 远超 max_tokens 估算）可越限。设计上的软限制（注释已注明）。若产品承诺「硬上限」则名不副实。

**附**：预估 `inputBytes/3` 对中文按字节/3 明显低估（中文 3 字节/字 ≈ 1 token/字），预留不足提前放行。

## 中危 9 — CA 回调不校验 state

`codearts/oauth.go:112-135`：callback server 监听 `127.0.0.1:port`，`mux.HandleFunc("/", handler)`（:124）任意路径收 `?code=`，`setCode`（:116）不校验来源匹配本次 state（`PollOAuth` 直接读 `sess.getCode()`，:158）。本机进程可抢先投喂 code。影响面小（仅登录、仅 loopback），属 CSRF 式缺陷。

**修复**：handler 严格校验 path == `/oauth/callback`，回调 URL 带 state 做比对。

## 中危 10 — context 不传播（**v3 真退化**，root 更克制）

复核验证：16 处 `context.Background()`（engine.go:108,183 兜底除外），含 executor.go:88/280、account.go:24/278/429、checkin.go:124、health.go:76、model.go:22/174、activity_aware.go:79、internal/checkin.go:168、runners.go:64/83。客户端断开 / host 取消请求时**不会**传导到上游 HTTP 请求，造成上游孤儿请求继续跑、占用并发预算。流式路径靠 `Close()` 关 resp.Body 缓解，非流式无此兜底。

> **真退化定性（diff 确认）**：root 旧版主路径仅 3 处 `context.Background()`，且全部在 `cli_sidecar.go:315,364,388` 用 `context.WithTimeout` 兜底——root 做到了克制与超时保护。v3 在主执行路径上 16 处裸 `Background()`，是**相对 root 的明显退化**（root 能做到，v3 没做到）。严重度上调。

**修复**：把 host 传入的请求 context（或带超时的子 context）传到 `engine.Do`；至少给非流式统一加超时（对齐 root 的 WithTimeout 兜底）。

## 中危 11 — SSEDecoder 单行无上限缓冲（复审新增；**root 同源**，流式路径）

`shared/sse.go:13-47`：`ReadBytes('\n')` 循环读取，对**未含 `\n` 的单行**无长度上限，数据全部塞进 `data bytes.Buffer`。恶意/异常上游返回一个无换行的超长响应（或二进制流——正是 #1 brotli 场景），解码器会无限缓冲直至 OOM。这是一个可被远程触发的 **DoS 面**。

**修复**：给单行/单事件加上限（如 4–8MB，超限返回错误终止流），与 `engine.Do` 的 `LimitReader` 上限对齐。

## 中危 12 — quotaReservations 泄漏，预留不可恢复（复审新增；**root 同源**）

`feature/schedule/intercept.go`：
- `:76-81`：`req.RequestID` 为空时自造 `quota-<ts>` 作为预留 key；但 `usage.handle`（:110）按 `rec.RequestID`（host 真实 id）删 —— **key 永不匹配，预留滞留 15min**，期间对该账号持续超额限额（用不满时尤其明显）。
- 更普遍的问题：`intercept_after` 预留后，若请求**失败、被 host 提前终止、或 host 不发 usage.handle**（如 4xx 早退、stream 异常断开），预留同样永不回填，滞留 15min 卡死该账号后续请求。

**修复**：预留 key 必须与 host 后续 `usage.handle` 的 RequestID 同源（让 host 传入或回读）；并给预留加**主动过期清扫**（现在只惰性清理），失败路径显式释放预留。

---

## 低危 / 健壮性清单

13. **`uid_masked` 泄漏完整 UID**：`account.go:72`、`health.go:50`、`growth.go:163` 都赋值 `= acc.UID`（未掩码），字段名与实际不符且暴露完整 uid。
14. **静默吞错归零**：`parseISOUnix`（account.go:531）/`numericFromAny`（:514）/`Store` 系列 `_ = json.Unmarshal` 失败都归 0，`token_expires_at` 可能显示错误值无提示。
15. **provider 模糊分类**：`hostauth.go:124-134` 用名称/类型/字段子串 `contains "codearts"` 判定，WB 账号 label 含 "codearts" 会误判。
16. **忽略 rand 错误**：`shared.RandomHex`（helpers.go:143）、codearts `randomHex`（crypto.go:148）、growth `GrowthClientToken`（growth.go:30）忽略 `rand.Read` 错误。
17. **`gzip.NewReader` 失败静默回落 raw**（engine.go:150-152）——下游再崩。
18. **`count_tokens` 硬编码返回 `{"input_tokens":0}`**（count_tokens.go:11），若 host 依赖它做成本/配额统计会失真。
19. **`pathEscape` 只替换 `/`**（growth.go:338），task code 含其它特殊字符不转义；应用 `url.PathEscape`。
20. **死代码 / 未用常量**：`core/wb_intl/types.go:15 ideVersion`、`pathBillingSumm`、`pathPaymentType`、`epCreditList/Claim/Confirm`（codearts types.go:30-32）均 0 引用；`executor.go:389-476` 的 `refreshLocks/authRefreshLock/refreshCredentialLocked/resolveAuthIndex` 与 `internal/runners.go` 重复且**未被任何路径调用**（死实现，且其未加锁版本正是 #5 的风险源）。
21. **注释串台**：`core/wb_intl/sanitize.go` 头注释写 "WorkBuddy CN"（应为 intl）；`wb_cn/products.go:65 productVertex` 空注释。
22. **台账 I/O 放大**：credits 2.5s×N 账号每次快照整文件读改 `workbuddy-credit-history.dat`（welfare.go:83）；`RunGlobalCreditTick`（activity_aware.go:66）2.5s 遍历所有账号 GetCredits，活跃账号 TTL 2s → 实际每 2.5s 全量上游拉取，账号多时压力大。
23. **无界 map 泄漏（复审新增，5 处）**：进程长期运行内存缓慢增长——
    - `internal/runners.go:20 refreshLocks` + `executor.go:391 refreshLocks`：每 authID 一个 `*sync.Mutex`，永不删。
    - `internal/request_status.go:24 reqStatuses`：且 Record 双 key 写（index:+id: 同一 auth 存两份），翻倍膨胀。
    - `internal/activity_aware.go:23 lastActivity`：账号删除后条目残留。
    - `internal/checkin.go:52 ckCache`、`feature/activity/growth.go:47 growthCache`：过期不删，账号多时无限增长（ckCache 有 40s TTL 但不清理过期项）。
    - `infoengine/infoengine.go` `cache/sf/invalidatedAt`：同样无上限。
    **修复**：全部加定期清扫或 LRU/TTL 淘汰。
24. **plugin_abi.go 边界三处（复审新增）**：
    - `hostRPCCall`（:122）`var resp C.cliproxy_buffer` 未初始化 `resp.ptr`/`resp.len`；若 host 不写这两个字段（错误路径），`GoBytes(resp.ptr,...)` 行为非确定。应在调用前显式置 nil/0。
    - `cliproxyPluginFree`（:99-103）用 `C.free` 释放由 `C.CBytes` 分配的内存——技术等价但语义错位（CBytes 走 malloc，混用不同分配器会崩）；保持配对一致即可。
    - `writeResponse`（:137-147）`C.CBytes` 失败时静默丢响应，host 收到空 buffer 难排查；应返回错误码。
25. **stream.go 解码 goroutine 泄漏 + 每事件一个 goroutine（复审新增；部分 v3 真退化）**：`engine/stream.go:59-63` 每个事件起一个新 goroutine 调 decoder；`Close()` 关 `s.closed` 但**不取消阻塞中的 decoder**（如卡在 `ReadBytes` 等数据），该 goroutine 泄漏直到上游发数据或断连。同时 per-event goroutine + 8 缓冲 channel，高频 burst 时 goroutine 创建压力大。**真退化定性**：root 旧版 `pumpExecutorStream`（`executor.go:240`）是**单 goroutine 同步循环** `reader.ReadBytes`，无此泄漏面；但 v3 同时引入了 root 没有的 idle watchdog（超时保护，属改进）。两者各有取舍——泄漏面是退化，idle 超时是改进。**修复**：复用单个解码 goroutine + 可取消的读（Close 时关 resp.Body 使阻塞的 ReadBytes 返回 error 退出），保留 idle watchdog。
26. **health.go chatBody 字符串拼接 JSON（复审新增）**：`feature/health/health.go:91` `[]byte('{"messages":[{"role":"user","content":"` + question + `"}],"max_tokens":256}')` —— question 来自 `RandomTestMessage`（固定词表，无注入风险），但若词表将来含引号/反斜杠会产生非法 JSON。应 `json.Marshal` 构造。
27. **wb_cn/wb_intl oauth：token 填充 uid（复审新增）**：`wb_cn/oauth.go:145-150` / `wb_intl/oauth.go:145-150` `uid = "wb-" + accessToken`（截 40）——把 **accessToken 当 uid 写入凭证**，token 即成为持久 uid 并出现在日志/文件名。token 轮换后 uid 漂移，且 token 明文落 uid 字段。建议用稳定的非密钥标识。

---

## 逐模块走查要点

### engine（网络层）
- `Do`/`OpenStream`：全局+每账号信号量、连接池、singleflight 设计得当；`redactProxyCreds`（:286）正确脱敏 userinfo。
- 问题：#1 brotli、#10 context、#17 gzip 静默回落、#25 stream goroutine 泄漏。
- `decodeResponseBody` 只认 gzip 是核心缺口。

### shared
- `helpers.go`：`RedactSecrets`/`StableUUID`/`IsSecretField` 正确；#16 rand 忽略错误。
- `store.go`：原子写 + 0600 正确；`ResolveStorePath` 依赖首个 auth 文件目录（多 auth 目录场景弱）。
- `hostrpc.go`：#4 单锁。
- `sse.go`：#11 单行无上限 DoS 面；多行 data 拼接、`[DONE]` 判定本身正确。
- `envelope.go`/`timeutil.go`/`log.go`：无问题。

### core（契约 + 三实现）
- `core.go`：Dispatch/Register 开关式分发清晰；`CreditSnapshot` JSON tag 对齐 UI 契约。
- **wb_cn / wb_intl**：`buildChatBodyProduct` 反指纹管线（角色归一→系统提示→sanitize→tool_choice 归一）正确；`identity.go` 头套详尽。问题：`Accept-Encoding` 声明 br/deflate 但引擎不解（#1，解码回退；三产品编码集差异是抓包真实指纹，**不算缺陷**）；refresh 走裸调（#5 经 health/oauth 触发）；oauth token 填充 uid（#27）。
- **codearts**：`crypto.go` P-256 low-S + DPoP + SDK-HMAC 规范化签名**正确**（排序、URI/query 转义、IsOnCurve 校验都在）；`build.go` `deriveChatID` 是 #7；`models.go` 多源合并 best-effort 合理；`oauth.go` 回调不校验 state（#9）+ `AfterFunc` 无停（#6）。

### infoengine（只读中继）
- 缓存 + singleflight + stale-while-revalidate + `invalidatedAt` 防陈旧回写（:300）设计细致；idle 账户按包过期对齐全局 tick 逻辑正确。
- 问题：#23 cache/sf/invalidatedAt 无界。

### feature/*
- `account.go`：字段投影全面；#2 写竞态、#13 uid_masked。
- `activity/*`：growth/travel/streak/lottery 逻辑完备，`maxLotteryDraws=50`（growth.go:621）有界防无界抽奖；`runGrowthTaskAutomation` 用 `AuthRefreshLock("growth:"+uid)` 做 per-account 串行（好），但与文件写锁不同命名空间（#2）；#23 growthCache 泄漏。
- `schedule/*`：#2、#8 配额软闸门、#12 预留泄漏。
- `health.go`：#5 裸刷新、#13 uid_masked、#10 context、#26 拼 JSON。
- `model.go`：无伪造兜底（空目录优于假 id）是正确取舍。
- `oauth.go`：#5 裸刷新；`HandleOAuthPoll` 遍历三 provider 匹配 state，逻辑 OK。

### internal
- `scheduling.go`：priority/weight 备份恢复设计周到；写文件无统一锁（#2）。
- `checkin.go`：streak/weekly 本地历史重建逻辑正确、bootstrap 回退合理；`RecordCheckin`（:396）全文档 RMW 无锁（#2）；#23 ckCache 泄漏。
- `welfare.go`：#22 I/O 放大；dedupe 逻辑正确。
- `runners.go`：`RefreshCredentialLocked` 是正确姿势（#5 应推广）；#23 refreshLocks 泄漏。
- `activity_aware.go`：#23 lastActivity 泄漏；UI focus TTL 设计合理。
- `request_status.go`：#23 reqStatuses 双 key 翻倍泄漏。
- `credit.go`/`mgmt.go`：无问题。

### main（ABI 层）
- `plugin_abi.go`：cgo 边界 `GoBytes`/`CBytes`/`free` 大体正确；#6 shutdown 空；#24 resp 未初始化 / free 错位 / writeResponse 静默丢响应。
- `executor.go`：SSE 折叠、配额 mapQuotaStatus（TM.00001041→429）设计对；#2/#10 相关；#20 死实现 refreshLocks。
- `management.go`：路由按 provider 前缀展开再归一，正确；`NormalizeProviderPath` 前缀顺序（workbuddy-cn 先于 workbuddy）处理了前缀包含关系（好）。
- `feature_import.go`：文件名 `SanitizeUID` 防穿越（:81）正确；多形态导入健壮。
- `runtime.go`：#3 双单例（注释与事实自相矛盾）。
- `assets.go`/`registration.go`/`count_tokens.go`：embed、能力声明无问题；count_tokens 硬编码 0（#18）。
- `provider_dispatch.go`：method 路由完整。

---

## 架构亮点（值得保留）

- **分层干净**：`core`(纯参数/解析) → `engine`(唯一网络层) → `infoengine`(只读缓存) → `feature`(业务)，无循环依赖。
- **加密正确**：P-256 low-S ECDSA、DPoP JWT、SDK-HMAC-SHA256 规范化签名，`keyFromJWK` 有曲线点校验。
- **并发基础设施**：per-account 信号量桶 + 全局信号量、singleflight、流式单 channel + idle watchdog（stream.go，虽有 #25 缺陷）、infoengine 防陈旧回写。
- **安全边界**：`SaveJSONFile` 原子写 + 0600；`IsSecretField` 投影剔除密钥；`RedactSecrets` 脱敏 Bearer/JWT；proxy URL scheme 白名单 + 日志脱敏；导入名防目录穿越；OAuth session TTL 自动清理防慢增长。
- **指纹工程**：产品矩阵（workbuddy/vscode/ide/cli）各自 UA/X-IDE/Accept-Encoding/body 规则，device token 共享检测（identity.go:63-101）防关联封号。

---

## 修复建议顺序

1. **#1 brotli/deflate 解码补回**（对齐 root 旧版 `decompressHTTPResponse`，否则 WB/intl 流式与非流式真实流量可能整体不可用）
2. **#2 统一 auth 文档写锁**（数据一致性，慢坏型、最难排查）
3. **#3 合并双引擎单例**（删 `runtime.go` 重复 `eng`，executor 改用 `internal.Eng`）
4. **#5 RefreshToken 全部走 RefreshCredentialLocked**（CA 账号安全）
5. **#6 shutdown 停 ticker**
6. **#7 chat_id 绑定会话而非内容**
7. **#11 SSEDecoder 加上限**、**#12 配额预留 key 同源 + 主动清扫**（新发现 DoS/卡死面）
8. **#4 HostCall 分锁**、**#9 回调校验 state**、**#10 context 透传**
9. **#23 无界 map 清扫**（长期运行内存稳定）、**#25 stream goroutine 生命周期**
10. 其余低危按需收敛

修完 #1–#6，这套 V3 即可上生产；#7、#11、#12 建议同批处理（均为复审确认的可远程触发/卡死面）。
