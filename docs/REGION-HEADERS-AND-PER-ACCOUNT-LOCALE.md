# 请求头中的地区信号 & 每账号 locale/timezone 可配置方案

## 一、现状：代码里能暗示地区的信号

### 1. CA（CodeArts / 华为）—— 信号最少

CA 是 AK/SK 签名，**没有浏览器指纹族**，地区完全由签名密钥与端点决定。

| 头 | 当前值 | 地区含义 | 可配置价值 |
|---|---|---|---|
| `X-Language` | 硬编码 `zh-cn`（5 处：chat/credits/account/models/action/oauth） | 内容语言 | ★★★ 高 |
| `app-id` | `CodeAgent3.0` | 产品标识，非地区 | — |
| `is_confidential` | `false` | — | — |
| `maas_type` | `benefit`（仅福利模型） | — | — |
| `Chat-Id` / `Session-Id` / `x-ot-session-id` / `user-session-id` / `x-ot-trace-id` / `x-snap-traceid` | 每请求生成 | 会话追踪，非地区 | — |
| OAuth 查询参数 `locale` | `zh-cn`（`oauth.go:95`） | 登录页语言 | ★ 低（登录期一次性） |
| OAuth 查询参数 `theme` | `2` | 主题，非地区 | — |

**CA 唯一真正的地区信号是 `X-Language`**（外加登录时的 `locale`）。签名/密钥体系把账号绑死在华为云区域，改语言不会改变计费或路由区域。

### 2. WB（WorkBuddy）—— 信号丰富，地区由"realm + product"共同决定

| 头 | CN 值 | Intl 值 | 地区含义 | 可配置价值 |
|---|---|---|---|---|
| `Accept-Language` | desktop/vscode=`zh-CN`，ide=`*`，**CLI 不发** | desktop/vscode=`en-US`，ide=`*`，CLI 不发 | 系统语言 | ★★★ |
| `X-Domain` | `www.workbuddy.cn` / `www.codebuddy.cn`(ide) | `www.workbuddy.ai` | **域名即区域** | ★★★（决定后端集群） |
| `Origin` / `Referer` | `https://<X-Domain>` | 同 | 来源站 | ★★（跟随 X-Domain） |
| `X-Product` | `SaaS` | `SaaS` | 产品线 | — |
| `X-Env-ID` | `production` | `production` | 环境 | — |
| `User-Agent` | `WorkBuddy/5.9.3 ... CLI/2.165.0` / VSCode / IDE / CLI 各不同 | `5.9.4 workbuddy-ai/...` | **产品指纹** | ★★（决定 product profile） |
| `X-IDE-Type` / `X-IDE-Name` / `X-IDE-Version` / `X-Product-Version` | VSCode/CodeBuddy 等 | 同 | 产品指纹 | ★★ |
| `X-Device-Token` | 合成 / 真实 | 企业号不发 | 设备绑定 | ★（指纹隔离，勿手动改） |
| `X-Enterprise-Id` / `X-Tenant-Id` | 企业号才有 | 同 | 企业域 | — |
| `x-stainless-*` 家族 | 6.25.0 / v22.21.1 | 同 | Node SDK 指纹 | — |
| `X-Stainless-Lang` | `js` | `js` | 运行时语言 | — |
| `baggage` (`codebuddy.session_id=...`) | 有 | 有 | 会话，非地区 | — |

**关键结论**：WB 的"地区"不是单个头，而是 **realm（CN/Intl，决定端点与 X-Domain）+ product（workbuddy/vscode/ide/cli，决定 UA 与端点）** 的组合。单纯改 `Accept-Language` 只是改"语言偏好"，**不会**把请求发到另一个区域——区域由凭证的 realm 和 `chatEndpoint(product)` 决定（`core/wb_cn/products.go:68`）。

补充（代码核对，`core/wb_cn/identity.go:271-315`）：
- `X-Domain`/端点由 `chatEndpoint(product)` 决定，与 `Accept-Language` 无关；IDE product 是唯一跨域的（CN IDE 打 `copilot.tencent.com` + `X-Domain: www.codebuddy.cn`）。
- `Accept-Language` 只在 desktop / vscode 分支设置；**IDE 发 `*`、CLI 完全不发**。
- 因此若给 CLI/IDE 强行注入 `Accept-Language`，会偏离抓包基线，需谨慎（见风险 3）。

## 二、可配置属性的设计

### 2.1 字段（与现有 product/proxy 同层）

`core/core.go` 的 `Account` 增加：

```go
// 可选的每账号 locale 覆盖。空 = 用 core 默认值（CN zh-CN / Intl en-US / CA zh-cn）。
Locale   string // BCP-47，如 "zh-CN" / "en-US" / "ja-JP"
TimeZone string // IANA 时区，如 "Asia/Shanghai" / "America/New_York"
```

持久化位置：凭证 JSON 顶层（与 `product`/`proxy_url` 同级），host 已能透传未知顶层字段（`Fields`），只需在 `ParseCredential` 里读入。

### 2.2 各 core 的生效点

| core | 头 | 映射规则 |
|---|---|---|
| CA | `X-Language` | `Locale` → 小写带连字符（`zh-CN`→`zh-cn`）；空则 `zh-cn`。OAuth `locale` 同源 |
| WB-CN | `Accept-Language` | 有 `Locale` 用 `Locale`；否则按 product 分支保持现状（desktop/vscode=`zh-CN`，ide/cli=`*`） |
| WB-Intl | `Accept-Language` | 有 `Locale` 用 `Locale`；否则 `en-US` |
| 全部 | `Accept-Language` 不应影响 `X-Domain`/端点 | **区域仍由 realm 决定，locale 只改语言** |

`TimeZone` 的用途：**不发请求头**（WorkBuddy/Huawei 上游不读 TZ 头；HTTP 标准也没有时区头）。它影响的是：
1. 面板展示（`token_expires_at`、积分周期到期、签到日界）
2. `feature/activity` 的定时任务（当前硬编码 `shared.CSTLoc`，`autoclaim.go:129`）
3. `shared.TodayCST()` 的"今天"边界（去重、每日积分）

> 若确实想让上游看到时区：可非标准地加 `X-Timezone: <IANA>`，但上游未验证接受该头，风险是把指纹搞成非官方形态。建议默认不发，作为可选开关（`X-Timezone` 空 = 不发）。

### 2.3 前端（每账号设置）

沿用现有 `accounts/product` 的交互模式：
- 下拉/输入：`locale`（预置 zh-CN / en-US / ja-JP / 自定义）、`timezone`（IANA 预置列表 + 自定义）
- 接口：新增 `POST /plugins/accounts/locale`（body `{auth_index, locale, timezone}`），写回凭证顶层
- 列表 `/plugins/accounts` 的 view 里输出 `locale`/`timezone`，`mapAccountItem` 透传
- 显示：账号详情面板新增一行

## 三、实现清单（改动面）

| 文件 | 改动 |
|---|---|
| `core/core.go` | `Account` 加 `Locale`/`TimeZone` |
| `core/codearts/core.go` 及其它 CA spec | `X-Language` 由 `acc.Locale` 归一化 |
| `core/codearts/oauth.go` | `locale` 查询参数同源 |
| `core/wb_cn/identity.go` | `Accept-Language` 用 `acc.Locale`（空则按 product 现状） |
| `core/wb_intl/identity.go` | 同上 |
| `core/codearts/core.go` / `core/wb_cn/core.go` / `core/wb_intl/core.go` | `ParseCredential` 读顶层 `locale`/`timezone` → `Account` |
| `feature/account/account.go` | 新增 `HandleAccountLocale`；列表 view 输出 |
| `management.go` | 注册 `/plugins/accounts/locale` |
| `ui/preview/index.html` | 账号设置加 locale/timezone 选择 + 保存调用 |
| `shared/timeutil.go` | 提供 `LocFor(acc) *time.Location`（fallback CSTLoc），供活动/展示使用 |

## 四、风险与取舍

1. **locale 不应改变区域路由**：只在请求头层面改语言，绝不动 `X-Domain`/端点的 realm 选择逻辑，否则会把 CN 凭证打到 Intl 集群（真机指纹/计费错乱）。
2. **时区无上游语义**：除展示与定时任务外，刻意不发时区头，避免制造非官方指纹。
3. **指纹一致性**：`Accept-Language` 与 product 的官方组合是抓包证据（见 `docs/CN_CHAT_COMPLETIONS_LIVE_HEADERS.md`）。强制给 ide/cli 设 `*` 以外的值可能与官方不符，建议对这两类 product 保留 `*`，只让 desktop/vscode 可调。
4. **CA 的 `X-Language` 是唯一有效项**：其他"地区感"字段（app-id 等）不要动。

## 五、优先级建议

- **P0**：CA `X-Language` + WB `Accept-Language` 的每账号覆盖（纯请求头，零风险）
- **P1**：前端设置面板 + 列表展示
- **P2**：`TimeZone` 用于展示与定时任务（`shared.CSTLoc` → `LocFor(acc)`）
- **P3**（可选、需实测）：`X-Timezone` 头开关