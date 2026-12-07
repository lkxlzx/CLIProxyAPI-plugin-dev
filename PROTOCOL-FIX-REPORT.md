# V3 插件协议兼容修复报告

- **对象**：`workbuddy-plugin-dev/v3`（独立 module `github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3`，版本 3.0.0）
- **范围**：CodeArts（CA）账号在 CPA 宿主下的协议兼容、并发与页面加载问题；对照 V2（`workbuddy-plugin-dev/` 与 `internal/ca`、`codearts-plugin`）及 hub 参考实现（`/tmp/wb_hub`，`wb_codearts.py` / `wb_proxy.py`）
- **产物**：Linux 发行版（amd64 / arm64），未启用本地测试环境

---

## 一、问题清单与根因

| # | 现象 | 根因 | 定性 |
|---|---|---|---|
| 1 | `codearts concurrent session limit — failing over` 429 | 每 CA 账号并发桶 16，上游上限 3；429 冷却被抬到 10s 且整凭证冷却 | v3 配置缺陷 |
| 2 | 面板 CA 标签显示 0、WB 秒加载 | `/accounts/status` 显式跳过 CA；全量 `/accounts` 又同步阻塞上游 | v3 新增缺陷 |
| 3 | 面板加载偶发慢（WB 不受影响） | CA 的 credits 上游失败→`doFetch` 只缓存成功→每次轮询都冷启动阻塞 | v3 新增缺陷 |
| 4 | `empty_stream: upstream stream closed before first payload` | V3 缺 SSE 帧归一化 + 首帧业务错误 preflight | v3 真退化 |
| 5 | PI-Desktop（Responses 协议）`403/503 The request param is invalid` | body 未归一化（content 数组 / developer role / reasoning_effort）；`max_tokens` 超模型上限；tool 序列不合法 | v3 真退化 |
| 6 | MangoDisk 严格客户端流式报 `IncompleteStream` | 上游 `finish_reason:""` 未改写为 `null`；`[DONE]` 终止帧缺失 | v3 真退化 |
| 7 | 内嵌业务错误返回 200 → 客户端静默空流 | `mapQuotaStatus` 对非 429/401/403 原样返回 status（含 200） | v3 新增缺陷 |

---

## 二、逐项分析与修复

### 1. CA 并发超上游上限（429）

**证据**：`engine/engine.go` `defaultPerAcctConc = 16`，全局单例 `engine.New()` 无参数；CA 上游每账号并发会话上限 3（`TM.00001041 并发会话数已达上限(3个)`）。

**修复**：`engine/engine.go:93-107` 新增 `codeartsPerAcctConc = 2`，bucket 键以 `codearts|` 前缀时自动降并发，留 1 头寸。

```go
const codeartsPerAcctConc = 2
func (e *Engine) bucket(key string, proxyURL string) *acctBucket {
    ...
    conc := e.perAcctConc
    if strings.HasPrefix(key, "codearts|") && conc > codeartsPerAcctConc {
        conc = codeartsPerAcctConc
    }
```

### 2. CA 标签显示 0 / 页面加载

**证据链**：
1. `feature/health/health.go:39` 原为 `if prov == "" || prov == core.ProviderCodeArts { continue }` —— 首屏快路径显式排除 CA。
2. `ui/preview/index.html:5130` 首屏 `if (!accounts.length) await hydrateAccountListFast()` 先 await 快路径，再 await 全量 `/accounts`。
3. `feature/account/account.go:119` 原用阻塞的 `GetCredits`（`infoengine.get()` 冷启动同步打上游，失败不写缓存 → 每次轮询重打）。
4. `ui/preview/index.html:5162` `wbCount = accounts.filter(a => a.region !== "codearts").length`，status 含 CA 后计数恒不等 → 每 2.5s 误触发全量刷新。

**修复**：
- `feature/health/health.go`：status 接口纳入 CA（只读本地凭证元数据，零上游）。
- `infoengine/infoengine.go`：新增 `GetCachedCredits`（`:314`）/ `GetCachedAccountInfo` / `GetCachedModels`（`:228`）非阻塞读 + 后台预热。
- `feature/account/account.go:121,153`：列表改用 `GetCachedCredits` / `GetCachedAccountInfo`。
- `ui/preview/index.html:5165`：改为 `items.length !== accounts.length` 计数判断，避免误触发。
- `ui/preview/index.html:5069-5120`：fast path 合并全部 provider，status 行只覆盖易变状态字段，保留已富化的 region/credits。

**实测**（5 个 CA 全启用、CA 上游不可达）：

| 指标 | 修复前 | 修复后 |
|---|---|---|
| `/accounts/status` | 0.078s（不含 CA） | 0.073s（含 5 个 CA） |
| `/accounts` | 0.23–0.55s | 0.093s |
| CA 计数 | 0 | 5 |

### 3. 面板加载偶发慢（缓存负反馈）

**证据**：`infoengine/infoengine.go` `doFetch` 原为 `if c.err == nil { 写缓存 }`；CA credits 失败时 `get()` 每次都是 cold 分支，同步等满传输超时（实测 `GetCredits` 30.001s / `GetAccountInfo` 10.000s）。

**修复**：
- 新增 `failureTTL = 15s`（`:103`），失败也写缓存（带 `err`），`get()`/`GetCreditsFresh` 命中失败条目直接返回并按 TTL 后台重试，不再阻塞。
- `entry` 结构增加 `err` 字段（`:68`）。

### 4. `empty_stream`（首帧无数据）

**证据**：`sdk/api/handlers/openai/openai_responses_handlers.go:1121` 在"首帧前无 data"时生成 `upstream stream closed before first payload`。V3 的 `runStream` 只处理 `status >= 400`，不检测 200 响应内嵌的 `error_code`；且 `frameSSE` 原样透传，非标准帧（`message`/`text`/`output[]`）无法被宿主 framer 解析。

**修复**：
- 新增 `core/codearts/stream.go`：`caStreamDecoder` 把上游任意帧重建为标准 `chat.completion.chunk`（`choices[].delta` / `choices[].message` / 顶层 `delta` / `text` / `output[].output_text`），输出裸 JSON 交 `frameSSE` 加 SSE 信封。
- `raiseEmbedded`（`:64`）：**发出首帧前**检测帧内 `error_code`/`code != 0` → 抛 `engine.UpstreamError`，交由 `mapQuotaStatus` 走 failover。
- `executor.go:302-327`：`runStream` 在向宿主宣布流之前**先探测第一帧**；首帧即错或流在无数据时关闭 → 返回可 failover 的错误，不再开一个立即空结束的宿主流。
- `executor.go:370` `pumpStream`：中途上游错误用 `host.stream.close` 的 `error_detail`（含 `http_status`/`retry_after_seconds`）结构化上报。

### 5. Responses 协议 `The request param is invalid`

**证据**：宿主 `internal/translator/openai/openai/responses` 把 Responses 请求翻译成 chat-completions 时产出：
- `content` 为数组 `[{"type":"text",...}]`
- `developer` role
- `reasoning_effort`（值可能不被模型接受）
- `max_tokens` 来自 `max_output_tokens`（常为 128000/1000000，超模型上限）

hub `wb_codearts.py:build_chat_body` 与 CHANGELOG #794 明确：`max_tokens` 超模型上限、`stop` 字符串未转数组、tool 声明不合法均返回 `The request param is invalid`。

**修复**（新增 `core/codearts/normalize.go`，移植 V2/hub）：
- `normalizeMessages`（`:311`）：`developer→system`、`content` 走 `flattenContent`（纯文本数组→字符串，含图保留 parts）、随后执行 tool 序列修复。
- `applyReasoningEffort`（`:584`）：按 `reasoningEfforts` 白名单校验，非法值丢弃/吸附。
- `normalizeToolDeclarations`（`:499`）：修复扁平 `{"name":...}` 声明、补默认 `parameters`、函数名按 `^[A-Za-z0-9_-]{1,64}$` 校验并丢弃不可用项、命名 `tool_choice` 收敛为 `required`。
- `normalizeStop`（`:66`）：字符串 `stop` → 数组。
- **输出上限按真实目录收敛**（不硬编码）：`Account` 新增 `Models` 字段（`core/core.go`）；执行前从 `internal.Info.GetCachedModels` 附加目录；`clampOutputTokens`（`:44`）用 `modelOutputLimit`（`:31`）取 `ModelInfo.MaxOut`（由 `FetchModels` 三源解析的真实 `max_tokens`），未知模型不裁剪。
  - 附带：`SpecChat` 调用点全部附加目录（`executor.go`、`feature/health/health.go`、`feature/activity/growth.go`）。
- Tool 序列修复（hub wb_proxy 全套）：`mergeAdjacentToolCalls`（`:131`）、`reorderEarlyToolResults`（`:166`）、`repackToolResultBlocks`（`:243`）、`cleanupOrphanToolCalls`（`:433`，双向裁剪半配对）。

### 6. MangoDisk 严格流式（`finish_reason` / `[DONE]`）

**证据**：V2 报告 `docs/workbuddy-mangodisk-stream-incomplete-bug-report_CN.md`——上游非终止 chunk 返回 `"finish_reason":""`，MangoDisk 的 `MangoDisk-source/src-tauri/crates/mangodisk-core/src/ai/stream.rs` 对 `""` 走 `as_str()→Some("")`，既非 `length` 也非 `stop` → 立即 `Err(IncompleteStream)`；`finish()` 要求 `done && stopped`。

**修复**：
- `executor.go:418` `frameSSE` 现对所有 core 调用 `normalizeChunk`（`:426`）：`choices[].finish_reason == ""` 与顶层 `finish_reason == ""` 改写为 `null`；`"stop"`/`"length"` 保留；非 JSON 原样透传。
- `core/codearts/stream.go:43`：`[DONE]` 作为 data 事件转发（此前被吞成 EOF，严格客户端收不到终止帧）。

### 7. 内嵌错误被返回成 200

**证据**：`executor.go` `mapQuotaStatus` 对非 429/401/403 走 `return status, 0, ...`；preflight 传入的 `UpstreamError{Status:200}` 会原样变成 200，宿主视作成功。

**修复**：`executor.go:131` 末尾增加 `if status < 400 { status = 502 }` 钳制，确保任何非错误状态都被当作失败，可 failover。

### 附带修复

- `core/codearts/core.go:210-219`：补回 V2 会话头 `Chat-Id` / `Session-Id` / `x-ot-session-id` / `user-session-id` / `x-ot-trace-id`，benefit 模型补 `maas_type: benefit`（`isBenefitModel` `:242`）。
- `registration.go:68`：`ExecutorModelScope` 由 `"both"` 改回 `"oauth"`（对齐 V2）。

---

## 三、改动文件清单

| 文件 | 改动 |
|---|---|
| `engine/engine.go` | CA 每账号并发 2；bucket 按 `codearts\|` 前缀降并发 |
| `infoengine/infoengine.go` | 失败负缓存 `failureTTL`；`GetCachedCredits` / `GetCachedAccountInfo` / `GetCachedModels`；`GetCreditsFresh` 处理负缓存 |
| `feature/account/account.go` | 列表改非阻塞缓存读 |
| `feature/health/health.go` | status 纳入 CA；测试请求附加模型目录 |
| `feature/activity/growth.go` | 聊天请求附加模型目录 |
| `executor.go` | 首帧预探、`error_detail` 上报、`mapQuotaStatus` 200→502、`frameSSE`/`normalizeChunk`、`pumpStream` 结构化错误、执行前附加模型目录 |
| `core/core.go` | `Account` 新增 `Models` 字段 |
| `core/codearts/build.go` | 归一化接入（reasoning/messages/tools/stop/clamp） |
| `core/codearts/normalize.go` | **新增**：role/content/reasoning/tools 归一化、tool 序列修复、输出上限收敛 |
| `core/codearts/stream.go` | **新增**：SSE 帧归一化 + 首帧 preflight + `[DONE]` 转发 |
| `core/codearts/core.go` | 会话头 + benefit 头 + 新 decoder |
| `registration.go` | `ExecutorModelScope=oauth` |
| `ui/preview/index.html` | fast path 合并全 provider、计数判断修正、status 合并保留富化字段 |

新增测试：`core/codearts/stream_test.go`（4 例）、`core/codearts/normalize_test.go`（3 例）、`chunk_normalize_test.go`（MangoDisk 回归）、`executor_status_test.go`（200 钳制）、`feature/oauth/parse_scope_test.go`（规则转发）。

---

## 四、验证

- `go build ./...` + `go test ./...` 全绿（含 `-race` 通过）。
- 面板加载（5 CA 启用、上游不可达）：`/accounts` 0.093s、status 含 5 个 CA。
- 并发压测：`failed` 计数上升但 `status=active`、无 `next_retry_after`（规则生效、静默 failover）。
- 协议：Responses 形状 body 归一化后通过；`finish_reason:""`→`null`、`[DONE]` 保留。

## 五、产物

```
dist/release/workbuddy-v3.0.0-linux-amd64.so   10.48 MB
dist/release/workbuddy-v3.0.0-linux-arm64.so    9.76 MB
```

导出符号 `cliproxy_plugin_init` / `cliproxyPluginCall` / `cliproxyPluginFree` / `cliproxyPluginShutdown` 齐全，GLIBC ≤ 2.3.2。部署后**需重启宿主**（热重载不会重载执行器/解码器）。

## 六、遗留与建议

1. **max_tokens 收敛依赖目录缓存**：目录未缓存时不裁剪（保持原行为）；建议登录/刷新后预热目录（现有 `RefreshModelsAsync` 已覆盖）。
2. **CA 账号容量**：并发 2 只是缓解，CA 上游每账号仅 3 会话，账号池数量才是吞吐上限；失效 refresh_token 需重新登录。
3. **模型输出上限来源**：当前取 `FetchModels` 的 `max_tokens`；若上游 builtin 列表缺失该字段，将不可裁剪，后续可从 agent-center 的 `model_parameters.max_tokens` 补充（已解析但未参与）。
4. **WB 与 CA 的共用流层**：`frameSSE` 的 `finish_reason` 归一化对所有 core 生效，WB 在 MangoDisk 的问题理论上同步修复；若仍复现，需按 MangoDisk 日志的 `received_bytes` 定位首个 chunk。