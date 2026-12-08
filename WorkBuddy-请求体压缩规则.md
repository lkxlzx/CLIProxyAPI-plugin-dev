# 请求体压缩规则（抓包实证）

> 数据：851 条请求，其中 474 条带 body
> 结论：**客户端只对两个接口压缩，其余一律明文**

---

## 1. 全量统计

| 分类 | 数量 |
|---|---|
| POST + gzip | **109** |
| POST + 明文 | 347 |
| GET（无 body） | 18 |

**压缩只发生在 2 个接口上，合计 109 条：**

| 接口 | gzip | plain | 占比 |
|---|---|---|---|
| `/collect` | 85 | 53 | **62% 压缩** |
| `/v2/chat/completions` | **24** | **0** | **100% 压缩** |
| 其余 40+ 个接口 | 0 | 347 | 0% |

---

## 2. 结论一：chat 100% 压缩

```
/v2/chat/completions   gzip 24 / plain 0
```

**24 次请求全部带 `Content-Encoding: gzip`，无一例外。**

包括：
- `conversation_topic`（标题生成，model=`wb-lite`）
- `conversation`（主对话，model=`deepseek-v4.1-flash` / `step-5`）

**另一个细节**：chat 请求**不发送 `Accept-Encoding`**（24 次全无）。也就是说：

```http
POST /v2/chat/completions
Content-Encoding: gzip          ← 请求体压缩
[无 Accept-Encoding]            ← 不要求响应压缩
```

这解释了为什么会话流式响应一直是明文 SSE——客户端放弃了响应压缩以换取流式实时性，但**请求体仍然压缩**（因为 prompt 动辄几十 KB）。

---

## 3. 结论二：其余接口 100% 明文

347 条 POST 全部无 `Content-Encoding`：

```
/v2/report                              75
/billing/meter/get-user-resource-*      20
/v2/billing/meter/checkin-activity-status 12
/v2/chat/busy                            9
/console/agent-gateway/*/mcp             27
/space/api/agent/v1/mcp                  9
/community/mcp                           9
/v2/activity/growth/buddy/info           8
/v2/plugin/device/auth/code              6
/v2/operation-platform/*                 12
/console/account(s)                      10
/cf-publish/api/publish                  5
... 其余
```

**特点**：这些都是小 body（`{}` 空对象、几百字节的 JSON）。低于压缩收益阈值，客户端直接明文发。

---

## 4. 结论三：`/collect` 是混合模式（62% 压缩）

```
/collect   gzip 85 / plain 53
```

这不是"某些请求压缩、某些不压缩"的静态规则，**是随机/自适应**。看时间线：

```
#1  07:42:50  plain   len=3000
#2  07:42:51  plain   len=1112   uid=undefined   ← SDK 初始化
#3  07:42:51  gzip    len=3000
#4  07:42:55  plain   len=2984
#5  07:43:00  plain   len=2972
#6  07:43:18  plain   len=2968
#7  07:43:28  plain   len=1640
#8  07:43:33  plain   len=1568
#9  07:43:41  plain   len=2968
#10 07:43:50  gzip    len=3000
#11 07:43:50  plain   len=3000
#12 07:44:09  gzip    len=3000
```

**没有明显的时间规律**——同一秒内既有 gzip 也有 plain。

这是 **Aegis SDK 内部策略**：可能按批次大小、队列积压、或内部随机决定。对插件无意义（插件不发遥测）。

---

## 5. 完整规则表

| 接口 | 请求体压缩 | Accept-Encoding |
|---|---|---|
| **`/v2/chat/completions`** | **必须 gzip** | **不发** |
| `/collect`（遥测） | 混合（62%） | `gzip, deflate, br` |
| 其余所有 POST | **明文** | 不定 |
| 所有 GET | 无 body | 不定 |

---

## 6. 对插件的修正

### 6.1 v3.0.14 的错误已撤销 ✅

v3.0.14 基于单次抓包看到"没有 gzip"就去掉了压缩。**v3.0.18 已恢复。**

### 6.2 当前实现是正确状态

```go
// core/wb_cn/core.go — SpecChat
raw, _ := json.Marshal(chatBody)
gz, gerr := gzipBytes(raw)
h := chatHeaders(...)
h.Set("Content-Encoding", "gzip")
```

**匹配实测：chat 压缩。**

其余接口（growth / billing / cloudagent / recommend）保持明文——**也匹配实测**。

### 6.3 唯一残留差异

插件没有实现 `/collect` 遥测，所以那个 62% 混合压缩**无影响**。

---

## 7. 为什么之前的判断会错

| 轮次 | 依据 | 结论 | 结果 |
|---|---|---|---|
| 2026-12-07 首次抓包 | 只看到 `checkin` / `report` 等小接口 | "官方不压缩" | ❌ 错 |
| 2026-12-08 全量抓包（851 条） | 看到 chat 24/24 gzip | "chat 必压，其余不压" | ✅ 对 |

**差别在于样本**：首次抓包没有触发 chat 请求（只发了探测用的只读接口），所以没看到 chat 也会压缩。

---

## 8. 一句话总结

**压缩是"按接口"决定的，不是全局策略：**

- **chat** → 永远 gzip（prompt 大，收益明显）
- **其他** → 永远明文（body 小，压缩反而增加开销）
- **遥测** → 随机混合（SDK 内部策略，与插件无关）

插件当前实现（chat 压、其余不压）**完全正确**。

---

*复核命令：*
```bash
# 看 chat 是否全部 gzip
grep '"path": "/v2/chat/completions"' capture_fl/full.ndjson \
  | python -c "import sys,json
for l in sys.stdin:
    h=json.loads(l)['req_headers']
    print(h.get('content-encoding','PLAIN'))" | sort | uniq -c
```
