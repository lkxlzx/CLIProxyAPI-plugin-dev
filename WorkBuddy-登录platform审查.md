# WorkBuddy 登录 platform 与登录 URL 参数审查

> 对象：`core/wb_cn/oauth.go`、`core/wb_intl/oauth.go`、`feature/oauth/oauth.go`、`ui/preview/index.html`
> 对照抓包（用户提供，2026-12-26）：
> - CN：`https://www.workbuddy.cn/login?platform=workbuddy&state=54c2ec7f-...&version=5.13.2&loginSessionId=12139b66-...&traceparent=00-dab08aaa...-ea6d29fa...-01&login_owner_id=17d2faa1-...&ww_device_nonce=f14f0185a7fdbc81acc4975e2f8770d1`
> - INTL：`https://www.workbuddy.ai/login?platform=workbuddy-ai&state=a8c84c71-...&version=5.12.5`
> 方式：静态审查 + 2026-12-26 对 `/v2/plugin/auth/state` 的匿名探测（4 组）
> 结论：审查时现状是 `platform=CLI` 且只透传 `authUrl`。**2026-12-26 按用户指示采用简单方案**：CN/INTL 的 auth/state `platform` 与凭证 `auth.platform` 同步改为 `workbuddy` / `workbuddy-ai`，登录参数追加与 nonce 逻辑不实施（见 §6）。

---

## 1 结论摘要

| 级别 | 问题 | 位置 |
|---|---|---|
| P0 | `platform` 默认值硬编码 `CLI`；`metadata["platform"]` 覆盖通道存在，但前端从不传 | `core/wb_cn/oauth.go:49`、`core/wb_intl/oauth.go:50`、`ui/preview/index.html:3845` |
| P0 | CN `platform=CLI` 时服务端返回的登录页 host 是 `copilot.tencent.com`；`platform=workbuddy` 才是 `www.workbuddy.cn`（实测） | `core/wb_cn/oauth.go:55-94` |
| P1 | 登录 URL 缺参数：CN 缺 `version` / `loginSessionId` / `traceparent` / `login_owner_id` / `ww_device_nonce`；INTL 缺 `version` | `core/wb_cn/oauth.go:74`、`core/wb_intl/oauth.go:75`（authUrl 原样返回） |
| P1 | `version` 常量漂移：代码 `5.12.3`，抓包 CN `5.13.2` / INTL `5.12.5` | `core/wb_cn/types.go:31`、`core/wb_intl/types.go:21`、`core/wb_intl/checkin.go:39` |
| P2 | 凭证 `auth.platform` 写死 `"CLI"`，与请求时的 platform 解耦（metadata 传了别的值也不跟着变） | `core/wb_cn/oauth.go:178`、`core/wb_intl/oauth.go:182` |
| P2 | `wb_cn` / `wb_intl` 的 OAuth 路径（Start/Poll）零单测 | 无 `*_test.go` 引用 `StartOAuth` / `pathAuthState` |

---

## 2 代码现状

| 位置 | 现状 |
|---|---|
| `core/wb_cn/oauth.go:48-55` | `platform := "CLI"`；`metadata["platform"]` 非空则覆盖；`POST {copilot.tencent.com}/v2/plugin/auth/state?platform=<platform>` |
| `core/wb_cn/oauth.go:74-93` | 解析 `data.state` / `data.authUrl`，`OAuthStart.URL = st.AuthURL` **原样返回**，不做任何 query 追加 |
| `core/wb_cn/oauth.go:177-178` | 登录成功后写凭证：`Platform: "CLI"`（字面量，非解析出的 platform） |
| `core/wb_intl/oauth.go:49-56` | 同上，`realmBaseURL = https://www.workbuddy.ai` |
| `core/wb_intl/oauth.go:75-94` | authUrl 原样返回 |
| `core/wb_intl/oauth.go:181-182` | `Platform: "CLI"` |
| `feature/oauth/oauth.go:299-329` | `/plugins/oauth/start` 把 body 的 `metadata` 透传给 `StartOAuth`；`/plugins/oauth/poll` 同理（`:331-385`） |
| `ui/preview/index.html:3832-3850` | 前端 start 请求 body 只有 `{provider, realm}`，**没有 metadata** → platform 永远走默认 `CLI` |
| `ui/preview/index.html:3687-3720` | 登录链接原样渲染为 `<a href>` / 复制按钮，无参数拼装 |
| `core/wb_cn/oauth.go:36-45`、`core/wb_intl/oauth.go:37-46` | `loginHeaders()` 用 `realmUA`，其中 `CLI/2.181.0` 是 UA 内嵌 CLI 的版本号，与 URL 的 `version` 参数（`pluginVersion`）不是同一个值 |

注：`credTokens.Platform` 仅被 `accountFields()` 提进 `auth_meta`（`core/wb_cn/core.go:96`、`core/wb_intl/core.go:89`），不参与任何请求头构造；`X-Client-Platform` 是另一套常量（`windows` / `workbuddy`）。

---

## 3 实测：platform 对 auth/state 返回值的影响（2026-12-26）

`POST /v2/plugin/auth/state?platform=<v>`，body `{}`，带 realmUA + `X-Requested-With`，无任何鉴权：

| 区域 | platform 入参 | 返回的 authUrl |
|---|---|---|
| CN | `CLI` | `https://copilot.tencent.com/login?platform=CLI&state=<uuid>` |
| CN | `workbuddy` | `https://www.workbuddy.cn/login?platform=workbuddy&state=<uuid>` ← **与抓包同构** |
| INTL | `CLI` | `https://www.workbuddy.ai/login?platform=CLI&state=<uuid>` |
| INTL | `workbuddy-ai` | `https://www.workbuddy.ai/login?platform=workbuddy-ai&state=<uuid>` ← **与抓包同构** |

两点直接结论：
1. 服务端按 `platform` 决定登录页的 host/路径：CN 只有传 `workbuddy` 才会落到 `www.workbuddy.cn/login`；传 `CLI` 落在 `copilot.tencent.com/login`。INTL 两边 host 相同，只有 `platform` 值不同。
2. 服务端返回的 authUrl **只含 `platform` + `state`**。抓包里多出来的 `version` / `loginSessionId` / `traceparent` / `login_owner_id` / `ww_device_nonce` 全部是桌面客户端拿到 authUrl 后自己追加的（见 `WorkBuddy-账号风控分析.md` §2.3 `openAuthUrl`），插件现在没做这一步。

---

## 4 抓包 vs 现状 参数对照

### 4.1 CN（`www.workbuddy.cn/login`）

| 参数 | 抓包 | 插件现状 | 差异 |
|---|---|---|---|
| host | `www.workbuddy.cn` | `copilot.tencent.com` | ❌ platform=CLI 导致 |
| `platform` | `workbuddy` | `CLI` | ❌ |
| `state` | 服务端下发 UUID | 服务端下发 UUID | ✅ |
| `version` | `5.13.2` | 无 | ❌ 缺；且常量是 `5.12.3` |
| `loginSessionId` | UUID（`globalLoginSessionId`） | 无 | ❌ 缺 |
| `traceparent` | `00-<32hex>-<16hex>-01` | 无 | ❌ 缺 |
| `login_owner_id` | UUID（`journeyOwnerId`） | 无 | ❌ 缺 |
| `ww_device_nonce` | 32hex（`~/.workbuddy/login-device-nonce`） | 无（全仓库无 nonce 相关代码） | ❌ 缺 |

### 4.2 INTL（`www.workbuddy.ai/login`）

| 参数 | 抓包 | 插件现状 | 差异 |
|---|---|---|---|
| host | `www.workbuddy.ai` | `www.workbuddy.ai` | ✅ |
| `platform` | `workbuddy-ai` | `CLI` | ❌ |
| `state` | 服务端下发 UUID | 服务端下发 UUID | ✅ |
| `version` | `5.12.5` | 无 | ❌ 缺；且常量是 `5.12.3` |
| 其余 4 项 | 抓包中没有 | 无 | —（见 §7） |

---

## 5 影响分析

1. **登录页与会话域（CN，P0）**：`platform=CLI` 的登录页在 `copilot.tencent.com`，`workbuddy` 在 `www.workbuddy.cn`。两 host 的 cookie / SSO 域不同：浏览器里已在 `www.workbuddy.cn` 登录过的用户不会自动带过去；登录后下发凭证的域名也可能不同（桌面抓包 refresh 打的是 `www.workbuddy.cn`，`core/wb_cn/testdata/desktop_http_20261210.json` 152 条全在该 host）。
2. **`ww_device_nonce` 的门控（P0/P1 关联）**：客户端源码只在 `platform.toLowerCase() === "workbuddy"` 时才拼 `ww_device_nonce`（`WorkBuddy-账号风控分析.md` §2.2/§2.3）。所以 platform 不改，后面补 nonce 也不符合客户端逻辑；顺序上必须先改 platform。
3. **登录审计链（P1）**：`loginSessionId` 被客户端同时当 OTel traceId 上报（`WorkBuddy-账号风控分析.md` §3.3），服务端用它把客户端遥测和登录记录对上。插件完全不传 `loginSessionId` / `traceparent` / `login_owner_id`，服务端视角这是一次"无来源"的登录。
4. **指纹一致性（P1）**：模型请求用桌面身份（`desktopUA = WorkBuddy/5.12.3 ... CLI/2.181.0`、`X-Client-Product: WorkBuddy`），登录却登记为 `CLI` 平台、`version` 缺失——同一条账号链路上登录身份与使用身份不一致。
5. **凭证字段失真（P2）**：`auth.platform` 恒为 `"CLI"`，即使通过 API 显式传 `metadata.platform` 也一样；该字段会出现在账号面板 `auth_meta` 里，展示值与实际登录方式不符。
6. **版本漂移（P1）**：抓包 CN 5.13.2 / INTL 5.12.5，代码常量 `desktopClientVersionCN` / `desktopClientVersionIntl` 都是 5.12.3（`checkin.go` 的 INTL 侧已单独写 5.12.5，两套并存）。

---

## 6 实施记录（2026-12-26，简单方案）

| 文件 | 改动 |
|---|---|
| `core/wb_cn/oauth.go:52` | `platform := "CLI"` → `platform := "workbuddy"`（附注释说明 host 影响） |
| `core/wb_cn/oauth.go:181` | 凭证 `credTokens.Platform`：`"CLI"` → `"workbuddy"`（与登录 platform 同步） |
| `core/wb_intl/oauth.go:51` | `platform := "CLI"` → `platform := "workbuddy-ai"`（附注释） |
| `core/wb_intl/oauth.go:184` | 凭证 `credTokens.Platform`：`"CLI"` → `"workbuddy-ai"`（与登录 platform 同步） |

其余保持不变：`authUrl` 仍原样返回（不追加 `version` / `loginSessionId` / `traceparent` / `login_owner_id` / `ww_device_nonce`）；metadata 覆盖通道保留。此前的参数追加 / nonce 持久化 / 单测改动已全部回退（diff 仅 2 文件 +9/-4）。

验证：`go build ./...`、`go vet`、`go test ./core/wb_cn ./core/wb_intl ./feature/oauth` 通过；2026-12-26 实测 `POST copilot.tencent.com/v2/plugin/auth/state?platform=workbuddy` 返回 `https://www.workbuddy.cn/login?platform=workbuddy&state=...`，`POST www.workbuddy.ai/v2/plugin/auth/state?platform=workbuddy-ai` 返回 `https://www.workbuddy.ai/login?platform=workbuddy-ai&state=...`。

---

## 7 待验证 / 未决

1. **[待确认] CN 轮询 host**：用 `platform=workbuddy` 在 `copilot.tencent.com` 建 state 后，`GET copilot.tencent.com/v2/plugin/auth/token?state=` 是否仍返回 `11217`/token。桌面抓包 refresh 打 `www.workbuddy.cn`，两者是否同源未证实。验证法：改 platform 后真实走一遍登录；或建 state 后轮询看返回码是否 11217 而非其他错误。
2. **[待确认] `ww_device_nonce` 来源字段**：风控报告只说服务端下发 `deviceNonce`、客户端持久化到 `~/.workbuddy/login-device-nonce`，响应里的具体位置未确认；简单方案下未使用该参数，留待后续。
3. **[待确认] `login_owner_id` 语义**：`journeyOwnerId` 是否可与 `loginSessionId` 同源生成，或需独立 UUID。
4. **[暂缓] 5 个登录参数（含 INTL 的 4 个轨迹参数）**：参数追加实现曾完成并经 10 个单测验证，2026-12-26 按用户指示回退，先只做 platform 改动；需要时可按本节保留的规则（顺序 `version/loginSessionId/traceparent/login_owner_id/ww_device_nonce`，CN version 5.13.2、INTL 5.12.5）重新落地。
