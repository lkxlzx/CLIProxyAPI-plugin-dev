# 请求头 / 指纹差异分析（全量抓包对比）

> 数据：`.wb-analysis/capture_fl/full.ndjson`（851 条请求 / 146 接口 / 6 个域名）
> 方式：按 UA、platform、鉴权方式分组，比对头集合差异
> 结论：**客户端有 7 套身份，插件目前只实现了其中 1 套**

---

## 0. 最重要的两个修正

### 修正 1：chat 请求**确实用 gzip**

```
/v2/chat/completions   24 次    content-encoding: gzip
/collect               85 次    content-encoding: gzip
```

**我上一轮基于单次抓包判断"官方不压缩"是错的。** v3.0.14 去掉 gzip 的改动应**回滚**。

### 修正 2：成长中心是**浏览器身份**，不是桌面客户端

实测成长接口的头：

```http
GET /v2/activity/growth/tasks
accept:            application/json, text/plain, */*
referer:           https://www.workbuddy.cn/profile/growth-center?fromSource=gwzcw.15291245.1529124
user-agent:        Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 ...
x-client-platform: workbuddy
traceparent:       00-<32hex>-<16hex>-01
[无 Authorization]
```

对比 chat 接口：

```http
POST /v2/chat/completions
accept:            application/json
authorization:     Bearer <JWT>
content-encoding:  gzip
user-agent:        WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0
x-client-platform: windows
x-ide-type:        WorkBuddy
x-device-token:    v3:...
[无 referer]
```

**完全不同的两套身份。**

---

## 1. 七套身份全表

| 族 | UA | x-client-platform | 鉴权 | 请求数 | 典型接口 |
|---|---|---|---|---|---|
| **browser** | `Mozilla/5.0 ... Chrome/...` | `workbuddy` | Cookie | **480** | growth/*、checkin、free-packages |
| **wb-desktop** | `WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0` | `windows` | Bearer + device-token | **218** | chat、msg-center、cloudagent |
| **wb-nocli** | `WorkBuddy/5.12.3` | — | Bearer | 42 | MCP 网关（genie-baas / agentmail） |
| **node** | `node` | — | Bearer | 42 | buddy/info、cf-publish、memory |
| **genie-monitor** | `genie-monitor/1.0.0` | — | 无 | 42 | /v1/metrics、/v1/logs |
| **undici** | `undici` | — | Bearer | 19 | connectors、market-plugins |
| **otel** | `OTel-OTLP-Exporter-JavaScript/0.52.1` | — | 无 | 8 | /v1/traces |

### 1.1 browser 族（480 条，占 56%）

```http
accept:            application/json, text/plain, */*
referer:           https://www.workbuddy.cn/profile/growth-center?fromSource=...
user-agent:        Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 ...
x-client-platform: workbuddy
traceparent:       00-...
```

**没有 Authorization、没有 device-token。** 靠 Cookie 鉴权。

**涵盖 90 个接口**，包括：
- 全部 `/activity/growth/*`
- `/v2/activity/growth/*`
- `/v2/billing/meter/checkin-activity-status`
- `/billing/meter/get-user-resource-free-packages`
- `/v2/report`（28 次）
- `/collect`（138 次，遥测）

### 1.2 wb-desktop 族（218 条）

完整 20+ 头，含 `Authorization` / `x-device-token` / `x-ide-*` / `x-conversation-*` / `content-encoding: gzip`。

涵盖 chat、msg-center、cloudagent、conversations。

### 1.3 wb-nocli 族（42 条）

```http
user-agent: WorkBuddy/5.12.3          ← 注意：只有一段，不是重复两段
```

用于 **MCP 网关**：
```
/console/agent-gateway/genie-baas/mcp    12
/community/mcp                           12
/console/agent-gateway/agentmail/mcp      9
/space/api/agent/v1/mcp                   9
```

**无 device-token。**

### 1.4 node 族（42 条）

裸 `user-agent: node`，用于：
```
/v2/activity/growth/buddy/info      8   ← 注意！这个走 node 而不是 browser
/cf-connect/websocket               6
/v2/plugin/device/auth/code         5
/cf-publish/api/publish             5
```

**`buddy/info` 有两套调用路径**：browser（`/activity/growth/buddy/info`）和 node（`/v2/activity/growth/buddy/info`）。

### 1.5 遥测三族

| UA | 接口 | 性质 |
|---|---|---|
| `genie-monitor/1.0.0` | /v1/metrics、/v1/logs | Aegis |
| `OTel-OTLP-Exporter-JavaScript/0.52.1` | /v1/traces | OpenTelemetry |
| `undici` | 各类业务 | Node 内置 fetch 默认 UA |

---

## 2. `x-client-platform` 三种取值

| 值 | 次数 | 场景 |
|---|---|---|
| `windows` | 254 | 桌面客户端 |
| `workbuddy` | 165 | **网页版成长中心** |
| `win` | 6 | 个别接口 |

**插件目前统一用 `windows`** —— 这对 chat 是对的，对成长接口是错的。

---

## 3. device-token 覆盖差异

### 有 device-token（224 次）

```
/portal/msg-center/message/summary            38
/v2/chat/completions                          24
/api/v2/open-platform/buddy/entrance          17
/v2/report                                    15
/v2/billing/meter/checkin-activity-status      12
/console/as/conversations/                     6
```

### 无 device-token（有鉴权）

```
/console/agent-gateway/genie-baas/mcp         12
/community/mcp                                12
/console/agent-gateway/agentmail/mcp           9
/space/api/agent/v1/mcp                        9
/cf-publish/api/publish                        5
/v2/operation-platform/market/connectors/*     6
/api/v2/open-platform/market-wb-plugins/list   4
/api/memory/global/route                       3
/v2/chat/prediction                            2
/api/memory/profile                            1
```

**MCP 网关和部分业务接口不带设备指纹。**

---

## 4. 对插件的影响

### 4.1 需要回滚的改动

| 改动 | 位置 | 处理 |
|---|---|---|
| 去掉 gzip | `core.go` SpecChat | **回滚**，恢复 `Content-Encoding: gzip` |

### 4.2 需要按域区分身份的

**当前问题**：插件对 growth/billing 用了 `billingHeaders`（桌面身份），但官方用的是**浏览器身份**。

| 接口族 | 应使用的身份 |
|---|---|
| chat | wb-desktop（`windows` + Bearer + device-token） |
| **growth 全部** | **browser（Mozilla UA + `workbuddy` + referer + Cookie）** |
| billing/checkin | browser（实测 12 次都是 browser） |
| msg-center | wb-desktop |
| cloudagent | wb-desktop |

### 4.3 Cookie 鉴权问题

浏览器身份用 **Cookie**，不是 Bearer。插件的 `credTokens` 只有 `accessToken`/`refreshToken`，**没有 cookie**。

这是当前的**硬阻塞**：如果要完全模拟成长接口的调用，需要拿到客户端登录后的 cookie。

**但从实测看**：我上一轮直接用 Bearer 打这些接口也返回 200 了（探测阶段）。说明**服务端两种鉴权都接受**。

所以插件的做法（Bearer + 桌面 UA）虽然和官方不一样，但能工作。

---

## 5. 差异清单

| # | 项 | 官方（browser） | 插件现状 | 影响 |
|---|---|---|---|---|
| 1 | UA | `Mozilla/5.0 ... Chrome` | `WorkBuddy/5.12.3 ...` | 中（可识别） |
| 2 | `x-client-platform` | `workbuddy` | `windows` | 中 |
| 3 | `referer` | `.../profile/growth-center` | 无 | 低 |
| 4 | 鉴权 | Cookie | Bearer | 低（都通） |
| 5 | `traceparent` | 有 | 有 | ✅ |
| 6 | `accept` | `application/json, text/plain, */*` | `application/json` | 低 |
| 7 | chat gzip | **有** | 无（被我去掉） | **高，需回滚** |
| 8 | device-token | browser 无 | 有 | 低 |

---

## 6. 建议

### 必须做

```go
// 1. 恢复 chat 的 gzip
h.Set("Content-Encoding", "gzip")

// 2. growth 域改用 browser 身份
func browserHeaders(...) {
    h.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 ...")
    h.Set("x-client-platform", "workbuddy")
    h.Set("Referer", chatBaseURL+"/profile/growth-center")
    h.Set("Accept", "application/json, text/plain, */*")
    // 不带 x-device-token
}
```

### 可选

3. 补 `traceparent` 到 growth 请求（现在只加了 trace 族的部分）
4. MCP 网关用 `WorkBuddy/5.12.3`（单段 UA，无 device-token）

---

## 7. 一句话总结

**客户端不是"一个身份"，是 7 套身份按接口族切换。** 插件目前只实现了 wb-desktop 一套，growth/billing 那批用错了身份——但因为服务端两种鉴权都接受，所以能用。

最关键的单点修正：**chat 的 gzip 要加回来**。

---

*原始数据：`capture_fl/full.ndjson`（851 条）。可用 `grep`/`jq` 复核任何一条。*
