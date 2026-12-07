# 阶段-1 前置定稿（P0 四件套）· V3 重构

> 动工前必须钉死的 4 件事。本文档定稿后即作为阶段0 的实现契约。
> 仓库：lkxlzx/CLIProxyAPI-plugin-dev 分支 V3（在 V2 基础上重构）。

---

## 一、engine.RequestSpec 定稿（P0-1）

**原则**：engine 是通用 HTTP 引擎、零 provider 知识；签名/流式分帧由 core 以回调注入。

```go
// engine/spec.go
package engine

type Signer func(req *http.Request, body []byte) error
// Signer：core 注入的每请求签名（CA 的 SDK-HMAC/DPoP、WB 若无需签名则 nil）。
// 注意：DPoP 每请求 jti/iat 不同 → 必须每请求调用，不能缓存。

type StreamDecoder func(r *bufio.Reader) (event []byte, err error)
// StreamDecoder：core 注入的流式分帧（SSE 的 data: 切分）。通用分帧可复用 shared/sse。

type RequestSpec struct {
    Method   string
    URL      string
    Headers  http.Header   // core 已组装好的全部基础头（UA/X-*/Content-Type…）
    Body     []byte
    ProxyURL string        // per-account 出网代理；""=直连/系统默认
    Stream   bool
    Timeout  time.Duration // 0=默认；流式建议 0(无总超时)+idle 另控
    Signer   Signer        // 可 nil
    Decoder  StreamDecoder // stream=true 时必填
}

type Stream interface {
    NextEvent() ([]byte, error) // io.EOF 结束
    Close() error
}
```

**契约**：
- engine 只看这 8 个字段 + 2 回调，**绝不出现 provider/账号私有字段**。
- core 的 `SpecChat/SpecCredits/...` 只返回 `*RequestSpec`，provider 差异全在 Headers 组装 + Signer/Decoder 回调里。
- engine 不解析 body、不懂签名内容、不懂 SSE 帧含义——只"照发、照切"。

---

## 二、指纹持久化 / 隔离设计（P0-2）

**现状核实**（`fingerprint.go`）：`accountMachineID/accountSessionID/accountDeviceToken` 已是 `sha256(hostBase|uid|label)` **纯函数派生** → 同一账号恒定、跨账号不同、并发安全（无共享可变状态）。**这已经满足"不串/不跳变"。**

**定稿（重构时必须保持 + 补强）**：
1. **纯函数派生，不引入可变缓存**：`BuildIdentity(acc)` 每次由 `acc.Account.UID` 派生，杜绝"缓存 key 错→串号"。
   - machineId = `stableUUID(hostBase, "machine", provider, uid)`
   - sessionId = `stableUUID(hostBase, "session", provider, uid)`
   - deviceToken：优先用凭证里的真 token（`sa.Auth.DeviceToken`，落盘在 auth 文件）；否则 `syntheticDeviceToken(provider|uid)`。
   - **关键补强**：派生必须带 `provider`，防"WB 和 CA 同 uid 撞"（跨 provider 也不同）。
2. **hostBase 来源**：OS 硬件 UUID；不可读时用**持久化 fallback 文件**（现有 `workbuddy-host-id.dat`，多实例共享 = 一台机器）。保证重启不变。
3. **真 deviceToken 落盘**：若拿到官方 SDK 真 token，写回 auth metadata `device_token`，下次读；不重新合成。
4. **契约测试（阶段1 必过）**：
   - 同账号连调 `BuildIdentity` 100 次 → machineId/sessionId/deviceToken **逐字节一致**。
   - 100 个不同账号 → 两两不同（含跨 provider 同 uid 也必须不同）。
   - 并发 100 goroutine 各用不同 acc → 互不干扰；同 acc 并发 → 全一致。

---

## 三、engine 并发分桶 + token 刷新竞态（P0-7 / P0-8）

### 并发分桶（P0-7）
**问题**：单一全局 worker 池 → 慢账号请求占 worker → 快账号排队 → 首字慢。
**定稿**：
```go
// engine：per-account(spec.ProxyURL+账号键) 独立 http.Transport（连接池）+
// 每账号并发配额；全局总量上限兜底。
type Engine struct {
    globalSem chan struct{}              // 全局并发上限
    perAcct   sync.Map                   // key -> *acctBucket{ sem, transport }
}
type acctBucket struct { sem chan struct{}; transport *http.Transport }
```
- `spec` 增加可选 `BucketKey string`（= `provider|uid`，由 core 填）→ engine 按桶取 sem/transport。
- 慢账号只占自己桶，不拖其他账号。
- 连接池复用 per (bucket+proxy)。

### token 刷新竞态（P0-8）
**问题**：CA refresh_token 一次性；刷新中另一请求进来若读旧 token 打上游=失败，读旧缓存=过期数据。
**定稿**：
- 刷新用 `singleflight`（key=`provider|uid|refresh`）合并：并发到达只触发一次刷新，其余等结果。
- 刷新成功 → 更新 acc + `hostAuthSave` 落盘 + `infoengine.Invalidate(acc, KindCredits|KindAccountInfo)`。
- 刷新中的请求：等 singleflight 结果后重试本次（不各打各的）。

---

## 四、UI 数据点清单（P0-3）

> 定调：UI 外观/交互不动；后端接口可自由重构；只改前端 `managementFetch`+字段映射薄层。下表是 UI 必须拿到的**业务数据点**（按界面区）。

### 4.1 账号管理区
| 数据点 | 来源(现接口) | UI 消费处 |
|---|---|---|
| 账号列表(多provider): auth_index/auth_id/name/label/nickname/uid_masked | `/accounts` | mapAccountItem |
| region(cn/intl/codearts) / provider / product / product_label | `/accounts` | 分类/出口角标 |
| disabled / status / status_message / unavailable | `/accounts` `/accounts/status` | 状态徽章 |
| credits{remain,used,size,percent,updated,packages[{name,remain,used,size,days,cycleEnd,expired}]} | `/accounts` | 积分列/卡片/积分账户 |
| plan{name,paid,trial,expires} | `/accounts` | 套餐 |
| checkin{supported,done,streak,daily,today,recent} | `/accounts` | 签到状态 |
| daily{supported,lit,streak,reward,recent} | `/accounts` | 每日活跃 |
| model_usage[{model,name,requests,input_tokens,output_tokens,total_tokens,limit_tokens,status}] | `/accounts` `/credentials` | 模型使用 tab |
| credit_history[] | `/accounts` | 积分流水 |
| domain/platform/chat_endpoint | `/accounts` | 概览信息 |
| success/failed/last_request_at/latest_request_status | `/accounts` `/accounts/status` | 请求计数/最近请求 |
| token_expires_at/token_quota | `/accounts` `/token-quota` | 凭证有效期/限额 |
| proxy/proxy_url | `/accounts` | 代理 |
| stats{total,cn_count,intl_count,ca_count,credits,credits_used,credits_total} | `/accounts` | 顶部统计卡/realm计数 |

### 4.2 活动中心区
| 数据点 | 来源 |
|---|---|
| 签到/每日任务状态、成长任务(tasks/campaigns)、猫旅行、连登抽奖、盲盒 | `/checkin` `/dailybonus` `/growth/*` |
| 自动领取时间表(per account HH:MM) | `/growth/auto-claim` `/growth/auto-travel` |
| 积分流水/积分账户汇总 | `/accounts/credits` `/accounts` |

### 4.3 模型中心区
| 数据点 | 来源 |
|---|---|
| 按 realm(cn/intl/codearts) 聚合模型目录{ id,name,description,credits,creditsValue,maxInput,maxOutput,supportsImages,proOnly,promotions... } | `/models` realms.*.models |
| plan/paid/来源(remote/static) | `/models` realms.* |

### 4.4 调度中心区
| 数据点 | 来源 |
|---|---|
| 每账号 priority/weight/临期/权重/请求数 | `/accounts` / `/scheduling` |
| 智能调度开关、调度规则分档 | `/scheduling` |

### 4.5 健康巡检区
| 数据点 | 来源 |
|---|---|
| 连通性/额度刷新/请求状态/错误 | `/accounts/status` `/accounts/test` `/request-error-logs` |

### 4.6 登录/导入（写+交互）
| 数据点/动作 | 来源 |
|---|---|
| OAuth start(url/state) / poll(status/auth) | `/oauth/start` `/oauth/poll`（WB & CA 两套）|
| 粘贴 JSON 导入 / 上传文件导入 | `/import` |
| 登录成功后刷新账号列表 | 触发 `/accounts` |

> 阶段3 逐条对账：每个数据点 UI 上都有正确值，外观不变。

---

## 五、阶段0 开工清单（前置定稿确认后）
1. `engine/`（Engine + RequestSpec/Signer/Decoder/Stream + 分桶 transport + 流式 pipeline + singleflight + idle 超时）+ 单测
2. `infoengine/`（强类型 GetCredits/GetAccountInfo/GetModels/GetCheckinStatus + TTL + singleflight + stale + 冷启动）+ 单测
3. `shared/`（envelope/helpers/credits类型/hostrpc/sseemit/authstore/chatbody/sse 通用分帧）
4. `core/core.go`（Core 接口 + Account/Identity/Credits/ModelInfo/Stream 类型）
5. `provider_dispatch.go`（switch provider 骨架）
6. 一处现有请求改走 engine 验证等价；`go build/vet/test -race` 全绿
