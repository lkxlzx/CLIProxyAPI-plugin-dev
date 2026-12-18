# WorkBuddy 三出口抓包与代码一致性复审

> **2026-12-11 修复后状态：国内 WB 已按抓包完成对齐，并通过离线回放；国内 IDE 与国际 WB 本次未改动。** 下方第 2 节起保留原审查结论作为修复前基线，修复清单与验收结果见文末第 10 节。

- **审查日期：**2026-12-11
- **结论：**`NOT FULLY CONSISTENT`。聊天主路径的多个固定字段和多数已覆盖请求形态对齐，但国内 WB、国内 IDE、国际 WB 均存在由原始记录与当前工作树直接确认的协议/生命周期差异；另有一个本地合成输入复现的 SSE 错误处理缺陷和一个 race detector 实测的并发缺陷。
- **审查对象：**当前工作树（包括本次开始时已存在的未提交、未跟踪修改），核心范围 `core/wb_cn`、`core/wb_intl`，并追踪 `executor.go`、`engine`、`infoengine` 的实际发送、缓存和响应处理链。
- **执行边界：**只读分析原始记录与代码；未发送线上请求、未触发签到/领取/消费、未改动账号数据。报告中不复述抓包凭证或个人目录值。

## 1. 范围、样本和证据口径

| 出口 | 审查的原始文件 | 样本口径 |
|---|---|---|
| 国内 WB | `cap/wb/http-20261210.jsonl`（1682 行）、`cap/wb/ws-20261210.jsonl`（2502 帧）；补充 `cap/live/http-20261210.jsonl`（188 行） | 主 HTTP 文件有 171 条 `/v2/chat/completions`，全部 200；`cap/live/http-20261210.jsonl` 是国内 WB 流量，不是 IDE。主客户端版本为 WorkBuddy 5.12.3 / CLI 2.181.0。 |
| 国内 IDE | `cap/codebuddy.jsonl`（112 行）、`cap/full.jsonl`（12 行）、`cap/live/http-20261208.jsonl`（192 行）、`cap/live/http-20261209.jsonl`（308 行）、`cap/live/ws-20261208.jsonl`（116 帧）、`cap/live/ws-20261209.jsonl`（1112 帧） | 共 624 条 HTTP 记录、184 条 chat：182 条 200、2 条 400。两条 400 都是 `hy4-preview` 服务不可用。早期 `cap/codebuddy.jsonl` 不含响应体；较新的 live 文件有响应体。IDE 指纹为 CodeBuddy IDE 5.0.0 / harness 2.188.1。 |
| 国际 WB | `cap/wb_intl/http-20261210.jsonl`（2193 行）和同目录 12 月 10 日 WS 文件（11502 帧） | HTTP 内有 9 条国内 `www.workbuddy.cn` 流量，已从国际统计排除；国际 chat 为 122 条（117 条 200、5 条 429）。12 月 11 日文件在审查期间持续追加，未作为稳定全量统计依据；该文件当时未见 chat。 |

重要分类防误：`cap/live/http-20261210.jsonl` 是国内 WB；国际 12 月 10 日 HTTP 文件混有国内 host；IDE 还包括早期 `cap/full.jsonl`，不能只读 `cap/codebuddy.jsonl` 和两个 live 文件。旧版 `_capture`、本地 sidecar 模拟服务、解包资源及旧报告都不作为本轮实机协议证据。抓包中工作目录、用户提示、工具定义、时间戳、token 和请求 UUID 等动态/环境输入不要求跨运行逐字节相同；这里只把稳定协议字段/构造规则偏差列为缺陷。

原始主 HTTP 样本已用 `python -I` 只读解析并统计；主文件 SHA-256（固定审查输入校验值）：

- CN WB `cap/wb/http-20261210.jsonl`：`25d7dfcd9c77666348afc4e1955b5b1973456bd8708592dc7a9fd7070f81a8e7`
- IDE `cap/codebuddy.jsonl`：`156c7a53b406cd63d13b48f46440561754d09387cb7b1ee66f73e83b4efb297a`
- INTL `cap/wb_intl/http-20261210.jsonl`：`909708777d54664a7c14fe98448bafe44f03175aa34651bed121effeb9a06c5e`

## 2. 审查结果摘要

优先级针对已确认实现缺陷；“设计差异”“证据不足”不等于服务端失败。AccountInfo 旧接口与旧 parser 配套使用，未执行线上请求，不能证明旧接口已失效；若迁移到 summary，须同时迁移 parser（旧 parser 读取 `data.Response.Data.Accounts`，summary 使用 `data.Packages/CreditGroups/TotalCredits`），否则会得到空额度视图。详见 `core/wb_cn/core.go:241-267`、`core/wb_cn/build.go:131`。

| 优先级 | 结果 | 类别 | 证据性质 |
|---|---|---|---|
| **P1** | CN 全局模型 temperature map 存在无锁并发写。两个并发模型目录解析已由 `-race` 实测报告 DATA RACE，写点 `core/wb_cn/build.go:375`。 | 运行时并发安全 | race detector 实测（临时 overlay，未改仓库） |
| **P2** | CN WB 与 IDE 的 config、计费、签到等端点 host 与代码固定 host 不同；部分稳定请求头也不匹配。 | 请求路由/指纹 | 原始行 + 当前代码直接对照 |
| **P2** | CN WB 对缺省会话 ID 生成 UUIDv7，但抓包中的 server-created 主 conversation ID 为 UUIDv4；CN 的 trace/request ID scope 复用主会话 key，未按每条 user interaction 更新。 | 身份与会话生命周期 | 原始 ID 分布 + 代码路径对照 |
| **P2** | CN WB harness 的 `contextWindowId` 在新 user turn 被代码新建；抓包显示不同 interaction 仍复用窗口 ID；growthEvent `inputLength` 只取最后一个 user message，若干实录事件计数不同。 | body/harness | 原始行 + 当前算法对照 |
| **P2** | INTL 三个 topic 请求中代码额外补入 `verbosity`、`temperature`；原始 topic 都没有这两个字段。 | 请求 body | 原始行 + 当前默认注入逻辑 |
| **P2** | INTL 5 条 429 的 4 组重试复用了同一 body 和 message/request IDs；当前实现对同一交互重复调用会增加 step 并新建 message ID。 | 重试幂等 | 原始重试行 + 当前代码对照 |
| **P2** | INTL valid/expired package 子查询的原始 header profile 与代码复用的 axios billing profile 不同。 | 计费请求身份 | 原始行 894–896 + 当前代码对照 |
| **P2** | executor 非流式路径把 SSE error frame collapse 成空 completion，后续错误识别失效。合成 SSE 输入已复现；本轮抓包没有相同 SSE error frame。 | 错误处理 | 临时 overlay 组合路径实测；非线上复现 |
| **P2** | CN WB AccountInfo 仍调用旧接口/旧 parser；与当前 summary envelope 不兼容，迁移不能只改 URL。旧接口本身是否失效未经线上验证。 | 额度/详情路径 | 原始响应结构 + infoengine/core/build 调用链静态核对 |
| **证据不足** | 国际 config 的设备头：抓包 4 条中 1 条缺失；该时刻客户端是否已有 token 未知，不能据此确认代码条件附带行为错误。 | 请求头 | 原始行 + 当前代码；未确认同等初始状态 |
| **P2/P3** | 国际 report telemetry 的插件生成事件与桌面记录字段集不同；当前证据只能确认结构偏差，不能证明服务端依赖缺少字段。 | 遥测 body | 原始事件结构 + 当前构造代码；影响未经服务端验证 |
| **P3** | CN/INTL 的 `/v2/report` 属桌面遥测与插件精简事件模型不同；本轮只认定 host/固定 envelope 差异，不把环境事件内容不同判成协议错误。 | 遥测边界 | 原始记录 + 适用范围限制 |

## 3. 国内 WB（WorkBuddy 桌面）逐项核对

主 chat 的正常字段整体覆盖较好：171 条请求分别为 `conversation/hy4flash-free` 54、`conversation:compact/hy4flash-free` 1、`conversation/deepseek-v4.1-flash` 113、`conversation_topic/wb-lite` 2，另 1 条 body 不可解析。主聊天 gzip、stream、模型参数、IDE/Agent 头和普通/标题 purpose 区分大体符合其代码分支；deepseek 的 `max_tokens=128000 / reasoning_effort=max / temperature=1`、hy4 的 `max_tokens=64000 / reasoning_effort=high / temperature=0.9` 与 body 构造/模型目录设计一致。以下是对照后未通过项：

| 项目 | 抓包证据 | 当前代码 | 判定 |
|---|---|---|---|
| `/v3/config` host/headers | `cap/wb/http-20261210.jsonl:136,449,741,1089` 及 `cap/live/http-20261210.jsonl:7`：`GET www.workbuddy.cn/v3/config`。 | `core/wb_cn/core.go:245-252` 固定 `realmBaseURL + pathConfig`；`core/wb_cn/types.go:5` 为 `copilot.tencent.com`。`core/wb_cn/identity.go:808-820` 还设置 Origin/Referer，并缺少实录的 `X-Client-*`、`X-Product`、`X-Request-ID`、`X-Requested-With` 组合。 | **P2 已证实差异。** 当前模型目录访问与采样到的 WB 桌面 config envelope 不一致；不可据此断言一定无法访问，但不能称为完全对齐。 |
| Billing summary/package host/body | `cap/wb/http-20261210.jsonl:547-548`，live 文件还有 summary/free 请求：host 为 `www.workbuddy.cn`。实录 detail page size 为 200，带 `Status:[0,3]` 及 free slice period 时间。 | `core/wb_cn/types.go:8` 将 `billingBase` 固定到 `www.codebuddy.cn`。`core/wb_cn/credits.go:161-179` 的 `creditsSpecWithCodes` 没有 `Status` 和 slice-period 时间；`FetchCredits` 的新 summary/paid/free 源见 `credits.go:76-115`。 | **P2 已证实 host 和 detail body 差异。** summary 空 body 路径对齐。 |
| Account detail 的实际额度来源 | 官方实录使用 summary + paid + free（见上）。 | `infoengine/infoengine.go:619-631` 获取 account-info 时直接调用 `SpecAccountInfo`；`core/wb_cn/core.go:241-243` 将其路由到 `SpecCredits` 的 legacy `/v2/billing/meter/get-user-resource`，而不是 `MultiCreditsFetcher` 新路径。 | **P2 路径不一致。** 额度轮询与账号详情实际触发的上游接口不同；旧接口仅作为 fallback 的注释与 account-info 实际实现不一致。 |
| Check-in | 状态请求 54 条（主文件 L8…1657）及 live 六条；claim 主文件 L545。host 为 `www.workbuddy.cn`。实录 UA 为 Electron/Chromium shell，并带 client/encoding 头。 | `core/wb_cn/checkin.go:103-127` 路径拼到 `billingBase`；`core/wb_cn/identity.go:823-860` 复用 desktop `billingHeaders`。`billingBase` 为 `www.codebuddy.cn`，UA/头集合不是实录 check-in profile。 | **P2 已证实 host 与固定头差异。** 状态/领取响应结构解析路径（`checkin.go:130-215`）与记录 envelope 结构匹配。 |
| Growth buddy info | 主文件 `cap/wb/http-20261210.jsonl` 中 83 条 `/v2/activity/growth/buddy/info`，包含 L72；live 另有两条。原始 UA 为 Node/harness profile，使用 `Accept-Encoding`、`Accept-Language`，无浏览器 Referer。 | `core/wb_cn/activity.go:161-169` endpoint path 正确；`activity.go:53-74,80-98` 用 Chrome UA、增长中心 Referer，且无对应 encoding/language 头。 | **P2 已证实 header profile 差异。** endpoint path 本身相符。 |
| Refresh | `cap/live/http-20261210.jsonl:6,163` 两次 refresh 均 200，host 为 `www.workbuddy.cn`；原始请求未声明 `Accept-Encoding`，响应未声明 `Content-Encoding`。 | `core/wb_cn/core.go:279-291` 使用 `chatHeaders` 构造 refresh headers，再追加 refresh 专用字段；会带入 chat 的 Agent/IDE/trace/baggage/Stainless/conversation 头，和 refresh 的窄 header profile 不同。 | **P2 已证实 header 差异。** “refresh 解压错误”未成立：这两次样本无压缩响应，当前也未手设 `Accept-Encoding`。 |
| 新 conversation ID | `cap/wb/http-20261210.jsonl:606,770` 为 conversation 创建请求；随后主聊天的 169 条 ID 为 UUIDv4，标题请求使用临时 v7 ID。 | `core/wb_cn/build.go:115-127` 缺 `conversation_id` 时直接生成 UUIDv7；core 未执行 captured 的 conversation-create 服务端流程。 | **P2 生命周期偏差。** 输入包含已有 ID 时的透传不等于完整模拟真实创建/返回 ID 流程。 |
| Interaction trace / request ID | 主 chat 的 conv-request/trace 统计是 interaction 级；一个 user turn 的多次 tool-loop 请求复用，新的 turn 换 interaction ID；title 与主请求可共享 trace/parent 但有不同 request ID。原始 trace 值符合 UUIDv4 变体。 | `core/wb_cn/core.go:163-177` 优先以宿主 sessionID 作为 `traceKey`；`core/wb_cn/identity.go:388-407` 将 conv-request/trace/parent 缓存在该 key，IDE 与 desktop 都用；`identity.go:479-494` 只令 span per request；`wbRandomHex` 定义在 `identity.go:32`，无 UUID v4 variant 设置。 | **P2 已证实生命周期/格式差异。** 当 sessionID 跨 user turn 稳定时，代码会把 interaction 级的 conv-request/trace/parent 变成 session 级；随机 hex 亦不保证实录的 v4 位型。 |
| Harness context window / telemetry length | `cap/wb/http-20261210.jsonl:617,626` 及 `156,163`：不同 interaction 的 conversation request/trace 变化但 `contextWindowId` 仍相同。增长事件 L156、472、831、1036 的 `inputLength` 计入多个 user 段（例如 27282、34021、7927、12354），不是仅最后一条 user 字符数。 | `core/wb_cn/harness.go:67-86,106-137` 把消息前缀作为 interaction key，新 user input 创建新窗口；`harness.go:229-254` 只数最后一个 user message；事件生成见 `harness.go:196-228`。 | **P2 已证实 body/harness 差异。** 首轮和同一 tool loop 内按 step 递增的基本形态有实现，但窗口的会话生命周期与累计长度口径偏离样本。 |

其他已观察桌面端接口（conversation create/list/sync、memory、MCP、cloudagent、busy/prediction、slots、活动、遥测等）在采集端点清单中，但并非都由 `core/wb_cn` 暴露为 `RequestSpec`。这些标为**核心范围未实现/不能按当前 core 作请求对照**，不将 UI/桌面本地工作目录、工具配置或 WebSocket 应用事件强行判作 core 的缺陷。报告文件以外的数据/时段亦不在结论内。

## 4. 国内 IDE（CodeBuddy IDE）逐项核对

chat 有 184 条，182 成功、2 条 HTTP 400。主 live 样本涵盖 conversation 与 topic；正常 conversation 的固定 header 集合 46 个，`CodeBuddyIDE/5.0.0`、harness 2.188.1、`/v2/chat/completions` endpoint 和 gzip 请求外形基本已实现。topic/chat 两个行为边界及以下共用 domestic core 偏差仍未通过：

| 项目 | 抓包证据 | 当前代码 | 判定 |
|---|---|---|---|
| 计费端点 host/profile | `cap/live/http-20261208.jsonl` 与 `...20261209.jsonl` 中 summary/paid/free 均发往 `copilot.tencent.com`。实录使用 IDE/realm 的 16-header envelope（含 IDE client 元数据）。 | domestic 共享 `core/wb_cn/credits.go:175-178,205-208` 拼 `billingBase`；`core/wb_cn/types.go:8` 固定 `www.codebuddy.cn`；`identity.go:823-860` 用 desktop billing headers。 | **P2 已证实 host/header 差异。** WB 与 IDE 的 billing realm 不能共用当前固定 host/profile。 |
| Topic body | IDE 的两条 topic 请求在 `cap/live/http-20261208/09.jsonl` 均无 `temperature`、`verbosity`；普通 turn 有这些参数。IDE topic 仍使用 `deepseek-v4.1-flash`，不能只凭模型名识别。 | `core/wb_cn/build.go:73-90` 的 IDE 默认块始终填 `verbosity=high`；虽仅非 topic 调用 `applyCNTemperature`，但 topic 仍会带入 verbosity。 | **P2 已证实 2/2 body 偏差。** 应像 WorkBuddy desktop 的 topic 处理一样对 IDE title purpose 单独 gate verbosity。 |
| Interaction ID 生命周期 | 12/08–12/09 主会话样本有 45 个 interaction ID/trace 组；同一 prompt 的 tool calls 复用，新 prompt 生成新 `X-Conversation-Request-ID` 和 trace。`X-Root-Request-ID` 在主请求与 conv-request 相同，topic 两次省略。 | `core/wb_cn/core.go:163-177` 将 sessionID 作为稳定 traceKey；`identity.go:388-407` 由该 key 缓存 conv-request；IDE path `identity.go:747-760` 再按 conv-request 缓存 trace/parent。 | **P2 已证实 interaction 与 conversation/session scope 不一致。** 普通同会话多轮会复用请求级/交互级 ID。Topic 省略 root 的判定代码 `identity.go:341-345,639-641` 与 2/2 样本一致。 |
| Conversation ID | 主 IDE 请求中会话 ID 与临时 title ID 有不同分布；主会话创建由 IDE workspace/会话服务参与。IDE 当前生产请求路径仍经过共享 `buildChatBodyWithModels` 的缺省生成逻辑。 | `core/wb_cn/build.go:115-127` 缺 ID 生成 UUIDv7；`core/wb_cn/core.go:159-160` 在 header 生成前走该 builder。 | **P2 条件性偏差。** 若调用方不给既有 conversation_id，插件自造 ID 不等同于 IDE 创建服务返回的会话 ID。生产请求是否总带 conversation_id，应由宿主输入契约确认。 |
| HTTP 400 业务结果 | `cap/live/http-20261208.jsonl:14,18` 两条 `hy4-preview` 都返回 `code=11102`、`retry_policy.retry=false`、模型未接入提示。 | executor 对 HTTP ≥400 统一 status 处理；CN route 没有把该错误改成成功，但错误信息只截断回传，不将错误 `actions`/display 多语言结构解析为结构化结果。 | **请求失败处理没有假成功问题；结果结构不完全透传。** 当前 core 的 chat request 构造不是这两条 400 的根因，服务端明确表示模型不可用。 |

IDE 样本还观察到 `/v2/agentos/localagent/registerWorkspace`、workspace WebSocket、background-agent 轮询、`/v2/report` 和 `/v1/traces`。它们不是 WB core 的 chat/credits/config API；其中工作目录来自 IDE 主机环境，不能要求共享插件固定成任一抓包机器的本地路径。

## 5. 国际 WB（WorkBuddy AI）逐项核对

样本按 `host=www.workbuddy.ai` 过滤后有 122 条 chat（117×200、5×429）。常规成功 chat 的 gzip、Stainless、trace/baggage 及主要固定 body 参数与实现相符；`/v3/config` 的国际 host 与 `core/wb_intl/types.go:7-10` 一致。以下仍有明确差异：

| 项目 | 抓包证据 | 当前代码 | 判定 |
|---|---|---|---|
| Topic body | 国际 12/10 HTTP L121、413、541 三个 `conversation_topic` 请求均无 `temperature` 和 `verbosity`；普通 87 个 conversation 有 `temperature=1`、`verbosity=high`。 | `core/wb_intl/build.go:72-90` 对所有 WorkBuddy 请求无条件补 cache/reasoning/verbosity/temperature；它未按 topic purpose 抑制后两个字段。 | **P2 已证实 3/3 body 偏差。** 应对 title/topic 按 purpose 调整参数。 |
| 429 重试幂等 | `http-20261210.jsonl:158→160、163→165、204→206→207、222→224` 四组中，429 后重试的 body 完全相同，conversation ID、conversation-request ID、message ID、request ID 和 harness stepIndex 均复用；其中一组出现两次 429 后成功。 | `core/wb_intl/interaction.go:150-159` 对已识别交互每次调用都 `stepIndex++`；`core/wb_intl/identity.go:260-264` 每次建 headers 都生成新 message ID；`core/wb_intl/core.go:157-167` 没有重试幂等识别/复用入口。 | **P2 已证实行为差异。** 调用方对同请求重放时会变成新的 interaction step/message identity，失去捕获客户端的重试关联；未证明上游一定按 ID 去重，因此不升级为数据重复的确定性影响。 |
| HTTP 429 错误分类 | 原始 L158、163、204、206、222 返回 `code=14003,msg="too many requests"`，含 `displayMsg`、`displayTips`、`actions=[SWITCH_MODEL,SUBMIT_FEEDBACK,RETRY]`，没有 `retry_policy` 或 `Retry-After`。 | `executor.go:266-347` 将所有 429 固定映射为 retry-after 1 秒，未读取 `code=14003` 或 display/actions 结构。 | **响应适配策略差异，影响未验证。** 1 秒是插件 fallback，原始响应未提供数值；缺少 display/actions 的结构化适配可确认，但本轮证据不能判定等待时长错误。 |
| Credits valid/expired 的 header profile | 国际 L894（valid）、895（expired）、896（valid）请求为 desktop UA、browser accept、`X-Product:SaaS`。同一采集中的 summary/paid/free 普通请求为 axios UA、`Accept: application/json`、Accept-Encoding gzip… profile。 | `core/wb_intl/credits.go:223-225,258-260` 的 valid/expired specs 均调用 `billingHeaders`；`core/wb_intl/identity.go:469-497` 固定 axios profile。 | **P2 已证实 3 条请求的 header profile 错用。** 普通 summary/paid/free 的 axios profile 与采样一致。 |
| Refresh | 国际样本的 refresh 成功；原请求无 `Accept-Encoding`，响应无 `Content-Encoding`，返回体带 `expiresIn`。 | `core/wb_intl/identity.go:504-523` 使用专门 `refreshHeaders`；`core/wb_intl/core.go:273-312` 处理 `expiresIn`。 | **本项通过本次证据核验。** 没有证据支持“refresh 压缩解码错误”。 |

### 5.1 国际版补充覆盖与核验边界

12 月 10 日国际 host 的核心端点覆盖：chat 122、config 4、summary 8、paid 8、free 11（slice 8、valid 2、expired 1）、refresh 2、report 170。OAuth state/token/account、payment type 和 legacy billing fallback 未在本轮国际样本中出现，不能据此验证其正确性。12 月 11 日文件持续追加，样本数只代表读取时快照。

- **设备 token：**`cap/wb_intl/http-20261210.jsonl:121,413,541,605` 的四种样本与 `core/wb_intl/identity.go:143-185` 合成结果在分段长度、版本头和时间字段外形上相符。尾段由本地 hash 合成；离线形状相符不证明服务端可验签或接受。
- **Config 设备头：**L2 不带 `X-Device-Token`，L340、520、878 带；`core/wb_intl/identity.go:458-460` 在本地 token 可用时附带。当前没有记录客户端在 L2 时是否已获取 token，故仅列条件差异/证据不足，不能确认是实现缺陷。
- **消息级扩展：**90 条可解析 chat body 含 `messageId`、`conversationRequestId`、`stepSeq`、模型名及 trace 等消息扩展字段。当前 builder 不合成全部字段，但会保留输入已有字段；宿主入参尚未逐项验证，因此不能断言实际请求一定丢失这些字段。
- **Report telemetry：**170 条请求包含 666 个事件；146 条匿名 profile、24 条认证 profile。官方 `chat_request_send`（L150、419、550、579、607）包含约 59 字段；`core/wb_intl/growth.go:22-75` 合成事件约 22 字段，agentName/agentType 也不同。匿名 header profile 相符，事件结构存在设计差异；未证实服务端必须依赖缺少字段，也不能把独立 `/v2/report` 与模型 body 的 `growthEvent` 混为一条链。
- **积分去重：**对 L21、364、474、479、515、874、880、891、894、895、896 逐条核对，当前 `Name|CycleStart|CycleEnd|Size` 键碰撞为 0。不将 `core/wb_intl/credits.go:197-199` 的去重键列为本轮已证实缺陷。
- **429 分类：**原始错误没有等待秒数；插件的 1 秒值是本地 fallback。可确认结构化 display/actions 未被专门解析，但无法从这些抓包确定应采用的冷却时长。此项属于响应适配策略差异，不能据此判定 1 秒违反上游约定。
- **正常 SSE：**117 个 HTTP 200 响应共解析到 14104 个正常帧，未见 error/code/msg 异常帧；其中 116 个响应观察到 usage 和 `[DONE]`。没有这些结束标记的个别记录应保留采集完整性限制，不能推定为服务端缺陷。

## 6. 公共发送/响应链

### 6.1 实测：非流式 SSE error 会被转为空 completion（P2）

`executor.go:164-180` 对非流式客户端先检查上游 body 是否为 SSE，再执行 `collapseSSEToChatCompletion`，之后才调用 `embeddedError`。`collapseSSEToChatCompletion` 在 `executor.go:448-567` 只累加 choices/content/tool/usage，不保留 SSE 中的 error envelope。临时 overlay 使用 `data: {"error":{"code":"TM.00001041","message":"busy"}}` 再跟 `[DONE]` 验证：裸 JSON 能被 `embeddedError` 识别；先 collapse 后错误码变空，保护断言失败（预期缺陷复现）。

这是**合成输入本地组合路径实测**，并非线上抓包复现：本轮 CN/IDE/INTL 主 chat SSE 帧均为正常 `choices/created/id/model/object/usage` 形态，未发现相应 error frame。现有 `executor_sse_test.go` 和 `executor_embedded_error_test.go` 分别覆盖正常 SSE 与裸 JSON 错误，没有覆盖这一组合。流式路径也尚未做上游 SSE error frame 的端到端检查。

### 6.2 实测：CN temperature map 写入没有写锁（P1）

`core/wb_cn/build.go:374-375` 在 `parseRemoteConfig` 中写全局 `cnModelTemperatures`；`core/wb_cn/temperature.go:35-51` 只在读取时持有 `RLock`，写入没有 `Lock`。并发 `ParseModels`/`parseRemoteConfig` 会竞争写入，另有并发 chat 读取风险。两个同步起跑的 `Core.ParseModels` 调用在临时 overlay 下由 `go test -race` 明确报告两条 DATA RACE，写点为 `core/wb_cn/build.go:375`。该测试临时文件/overlay 已清理，工作区源码未更改。由于它可发生于不同账号并行刷新模型目录，且 Go 并发 map 写还可能直接 fatal，优先级 P1。

### 6.3 其余发送层边界

`engine` 按产品显式设置的 `Accept-Encoding` 关闭 Go 自动解压，再根据响应 `Content-Encoding` 解压；SSE 解码器为通用 `shared.SSEDecoder`。本轮未发现证据表明 gzip 请求体签名/压缩字节在正常 chat 样本中构造错误。由于未进行线上请求，不能把“代码/抓包字段匹配”表述为实际上游验收通过。

## 7. 回归与构建验证

测试由本地离线、安全白名单执行；明确排除会读取真实 device token 或固定磁盘账号导出的两个测试。未执行线上 API、OAuth refresh、签到领取、账号持久化、host stream RPC 或线上 failover。

```text
go test -mod=readonly -count=1 -timeout=90s -json \
  -skip='^(TestCompareWithRealToken|TestNormalizeHubAccount)$' \
  ./core/wb_cn ./core/wb_intl ./infoengine ./engine .
结果：exit 0；202 个顶层测试 + 56 个子测试通过

同一白名单命令加 -race：exit 0；基线测试未报告 race

go build -mod=readonly ./...：exit 0
go vet -mod=readonly ./...：exit 0
```

白名单回归中的 142 个国内核心、32 个国际核心、10 个 infoengine、7 个 engine、11 个根包测试通过。随后额外的两个临时 overlay 审计用例**有意以 exit 1 结束**：其断言分别确认 race detector 检出了 temperature map race，以及 SSE error 在 collapse 路径丢失；这不是既有回归失败。overlay 临时目录已删除，未留下测试文件。测试未覆盖真实 host 路由、TLS/代理、线上服务容错和所有 capture endpoint。

## 8. 修正优先顺序

1. **先修 P1 race：**temperature map 写入使用同一 `cnTemperatureMu` 写锁，或在解析结果中传递不可变模型参数，避免共享可变 map；补并发 `ParseModels` + `-race` 回归。
2. **修复 SSE error 保真：**collapse 前解析/保留 SSE error 事件并走相同的错误分类；补 SSE error → non-stream 响应的回归测试，同时覆盖流式首帧错误。
3. **按 product/route 拆分 host 与 headers：**WB desktop、CodeBuddy IDE 的 config/billing/checkin/refresh 不应共用不匹配的 `billingBase` 或 header profile；依据本报告表中的 endpoint 逐项配置并用 capture fixture 测 method/host/headers/body。
4. **校正 interaction/harness scope：**把 interaction ID 与持久 session ID 分开；conversation ID 用实际上游返回/调用方传入的值；将 contextWindow 生命周期和 growth `inputLength` 以抓包行为固化为测试。
5. **国际 topic/retry/credits profile：**topic 不注入 verbosity/temperature；对同一逻辑重试复用原始身份与 step；valid/expired 采用抓包对应的 header builder；解析 `14003` 的 display/action 语义，等待时长不要伪装成上游显式值。
6. 修正 AccountInfo 实际走旧 `/v2/billing/meter/get-user-resource` 的路径；针对 report/遥测区分“业务数据随运行变化”和“固定请求 envelope”，避免把全部桌面遥测强行仿造成一条插件事件。

## 9. 最终判定

**当前不能签署“国内 WB/IDE、国际 WB 与抓包逻辑完全一致”。** 具体原因不是动态输入导致的字节差异，而是已列出的稳定 host/header/body/ID 规则不一致，加上两项可重复的本地缺陷验证。修复后需要按同一 capture corpus 重新运行逐字段对比，并追加实际上游验证，才能把状态提升为 `VERIFIED`。

## 10. 国内 WB 修复与验收（2026-12-11）

本节只针对 `core/wb_cn` 的 WorkBuddy 桌面出口。国内 IDE 的聊天对齐修复另见第 11 节；国际 WB 与 CodeArts 本次未改动。

### 10.1 修复项与落点

| 原问题 | 修复 |
|---|---|
| CN 温度目录 map 无锁写入 | `parseRemoteConfig` 先在局部构造目录，再在 `cnTemperatureMu` 下整体替换；配置业务错误不再覆盖上一份可用目录（`core/wb_cn/build.go`、`temperature.go`） |
| config / billing / check-in / refresh / growth / recommend / report 的 host 与 header 错配 | 新增 WB 专用 profile：`core/wb_cn/desktop_profiles.go`；`SpecModels`、`RefreshToken` 按产品选择 route（`core.go`） |
| 额度 detail 缺字段、free 请求被 summary 缩窄 | WB 个人 free 请求固定抓包中的 11 个 PackageCodes、`Status:[0,3]` 与当日 slice 起止；summary 不再缩窄 free（`credits.go`） |
| 账号详情走旧接口与旧 parser | WB `SpecAccountInfo` 改走 summary；`ParseAccountInfo` 按 `data.Packages/CreditGroups` 解析，旧嵌套结构仍兼容 IDE（`core.go`） |
| conversation 每请求新生成 v7、trace 无 v4 位型、interaction 被 session 级复用 | 新增桌面状态机 `core/wb_cn/desktop_interaction.go`、基础头 `desktop_headers.go`：会话按 account/product/宿主 session 锚定并复用 UUIDv4；interaction 的 conv-request/trace/parent 按 user turn 维护，topic 复用主交互 trace/parent 但使用独立 window；trace 生成带 UUIDv4 位型；`isCompactInternal` 识别 compact 并发送 `X-Context-Compacted` |
| harness 窗口每轮新建、growth 长度只取最后一条 user | 窗口按抓包规则跨 interaction 复用、在工具历史后替换；growth `inputLength` 按抓包 8/8 口径计算（新窗口=上下文 user+assistant 文本 UTF-16，复用窗口=本轮 user） |
| `reasoning_effort=none` 未按目录能力校验 | 读取 `canDisableThinking`，WB 非标题请求对不支持关闭思考的模型移除 `none`；IDE 行为不变 |
| 非流式 SSE 业务错误被折叠成成功 | `executor.go` collapse 前保留完整错误 envelope；流式 preflight 与 pump 也检查错误帧 |
| usage 扩展字段静默丢失 | `usage.go` 保留 `completion_thinking_tokens`、`original_credit` 及嵌套明细原始 JSON |

### 10.2 验收证据

- 新增脱敏 fixture `core/wb_cn/testdata/desktop_http_20261210.json`：只读扫描原始 1870 条 HTTP 记录，覆盖本轮已实现的 385 条来源记录、152 个静态变体；凭证/随机 ID/长度脱敏，headers 键与静态值、host、query、body 均按来源行校验（`desktop_capture_replay_test.go`、`desktop_profiles_test.go`）。
- `TestWBDesktopOriginalCaptureReplay` 对原始 170 条可解析 chat body 离线重放：purpose、静态 headers、body 参数、step/previous、ID 分组关系、growthEvent 出现与 `inputLength` 均按抓包比较；重放时移除输入中的 `harnessMetadata/growthEvent`，验证默认推导而非依赖原值。
- `go test -mod=readonly -count=1 ./...`：通过（含国内 WB、国内 IDE、国际 WB、CodeArts、infoengine、engine、根包）。
- `go test -mod=readonly -race -count=1 ./core/wb_cn`：通过；全仓离线测试同样通过。
- `go build -mod=readonly ./...`、`go vet -mod=readonly ./...`：通过。

### 10.3 仍需注意的边界

- **不可从输入精确复原的桌面状态**：工作目录、真实 system prompt、工具集合、任意客户端内部的 context-window 决策，均属运行环境输入；默认规则匹配抓包，但需通过 `metadata.workbuddy` 显式控制时以显式值为准。
- **未在抓包中出现的端点**（paid packages、企业额度、legacy fallback、OAuth、growth 任务/旅行/抽奖等）保持原行为，未按猜测修改。
- **`/v2/report`** 仍只发送插件精简事件；不冒充桌面完整遥测。
- 本次未发送真实上游请求，因此“字段与抓包逻辑一致”由离线回放证明，不等于线上服务端验收。

## 11. 国内 IDE 聊天对齐修复（2026-12-11）

### 11.1 范围修正

本节只处理 CodeBuddy IDE 的 `/v2/chat/completions` 请求链：请求 body、purpose/type headers、conversation/interaction/request 生命周期和 IDE harness。插件积分系统只有国内 WB 与国际 WB 两个出口；本次**未新增、未迁移、未修改 IDE 积分或 AccountInfo 额度路径**，`credits.go`、`SpecCredits`、`SpecAccountInfo` 的既有行为保持不变。

IDE 抓包验收口径修正为 181 条官方 harness 请求：179 条主请求、2 条 topic；`cap/full.jsonl` 中的精简 IDE body 和非 IDE 行单列，不并入该分母。

### 11.2 已实施修复

| 对齐项 | 修复内容 |
|---|---|
| purpose/type | `buildChatBodyWithPurpose` 只计算一次 IDE purpose；主请求发送 `conversation/main` 和 root，topic 发送 `conversation_topic/auxiliary` 并省略 root |
| topic 参数 | topic 保留 `cache_retention=long`、`reasoning_summary=auto`、`stream_options.include_usage=true` 和 `reasoning_effort=none`；移除 verbosity、temperature、max token、tools 及相关 tool envelope |
| interaction scope | IDE 使用独立状态机；同一 user turn/tool loop 复用 conversation-request/trace/parent，新 user turn 创建新 interaction；request/message/span 每请求更新 |
| topic 关联 | topic 使用独立 conversation、interaction、request、span、window，但继承父 interaction 的 trace/parent；topic 先于主请求时也能正确关联，不推进主 step/previous |
| conversation | 显式 conversation/session 输入优先；无稳定输入时隔离生成；主会话沿用已建立 conversation，避免每次调用重造 wire conversation |
| harness | 固定 `harnessVersion=2.188.1`，不生成 `growthEvent`；window 默认按 session 复用，显式 metadata/control 可替换；previous 仅引用同 interaction 前一步，topic 不污染主状态 |
| 状态隔离 | IDE 状态按 provider/account/domain/product/session 命名空间隔离，不复用 WB desktop 状态机 |

### 11.3 离线验证

- IDE 专项生命周期、topic、参数和状态隔离测试通过；国内 `core/wb_cn` 全包 `go test -mod=readonly -count=1 ./core/wb_cn` 通过。
- 全仓 `go test -mod=readonly -count=1 ./...` 通过。
- `go test -mod=readonly -race -count=1 ./core/wb_cn` 通过。
- `go build -mod=readonly ./...` 通过。
- `go vet -mod=readonly ./...` 通过。
- `git diff --check` 的未通过项来自既有 `core/wb_cn/package_codes_test.go` 行尾格式差异；IDE 修复文件单独检查通过。

### 11.4 未扩大的边界

- IDE 的 `/v3/config`、check-in、refresh 在本轮指定 HTTP 样本中没有命中，因此未按国内 WB 的 profile 推测修改。
- IDE context-window 完整轮换触发条件没有从样本唯一还原；实现把显式 metadata/control 作为优先输入，缺省规则只复用当前 session window。
- 本轮仍未发送真实上游请求；离线字段/关系回归不等于线上服务端验收。
