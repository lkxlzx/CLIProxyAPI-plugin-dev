# WorkBuddy × CodeArts 插件 · V3

独立 go module `github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3`。V2 的完整重写：三核心物理隔离、专用并发引擎、只读数据中转、UI 接口全对齐，已在真实 CPA 宿主端到端验证通过。

## 分层
```
ABI(plugin_abi.go) → feature(6 模块) → provider_dispatch(switch)
   → [infoengine(只读数据中转) ∥ engine(并发网络 I/O)]
   → core(3 个完全独立: wb_cn / wb_intl / codearts)
   → shared(无状态工具/类型)
```

## 模块
- **engine/**：唯一网络层。通用 HTTP 引擎（零 provider 知识）+ 每账号并发分桶 + 连接复用 + 流式 pipeline（首字快 / idle 超时）+ singleflight + UpstreamError(429) + gzip 请求/响应处理。签名/分帧由 core 以 `Signer`/`StreamDecoder` 回调注入。
- **infoengine/**：只读数据中转。`GetCredits/GetAccountInfo/GetModels` + TTL + singleflight + stale-while-revalidate + 冷启动 + `Invalidate`。零解析零写。
- **core/**：Core 契约 + 共享类型 + `switch Dispatch`。三核心各自实现、**零业务共享**（请求参数/指纹/端点/解析全各写各的）：
  - `core/wb_cn`：WorkBuddy 国内版（copilot.tencent.com / workbuddy.cn / codebuddy.cn）
  - `core/wb_intl`：WorkBuddy 国际版（workbuddy.ai）
  - `core/codearts`：华为 CodeArts（STS + DPoP + PKCE）

## 功能（全部对真凭证端到端验证）
- **认证**：三平台 OAuth（CA PKCE+DPoP+callback；WB state→token）；WB token 过期自动刷新（expiresIn/JWT exp 解析 + 落盘）
- **账号**：列表 / 详情 / 启停 / 代理 / 测试 / 续期 / 产品切换
- **积分**：WB billing 余额+套餐解析；本地福利积分账本（签到/成长/旅行动作精确累加+按天去重）
- **模型目录**：真 `/v3/config` 富化解析（credits/proOnly/tiers/variant/reasoningEfforts）+ 多 provider 注册
- **活动中心**：签到（CA delivery→claim→confirm；WB daily-checkin）、成长任务（accept/claim）、猫猫旅行、连登 tier/抽奖、Buddy 盲盒、每日活跃上报、全自动领取/自动旅行调度器
- **Token 配额**：请求级准入拦截（intercept_after 估算+预留，超限 429）+ 精确 usage 记账 + 周期滚动
- **保底积分**：每账号可设 `credits_floor`，剩余积分 ≤ 保底值时执行器准入返回 429（retry_after=300s），触发 CPA 自动换号；余额未知时放行并记 warn，避免上游抖动误伤全部账号
- **智能调度**：按临期/近效期余额回写 priority/weight（CPA 原生 WeightedRoundRobinSelector 消费）
- **请求状态**：每账号最近一次请求结果 → 面板"可用状态"列

## 客户端指纹（风控关键）
- **四种客户端产品**：workbuddy 桌面 / cli / ide / vscode，各自独立的 UA / X-IDE-* / Accept(Encoding) / 端点 / 请求体规则 / gzip（凭证 `product` 字段决定走哪套）。四种均真机 200 通过 WB 上游。
- **chat 反指纹清洗**：去客户端身份指纹（Claude Code / Codex / DeepSeek 等）、developer→system、system prompt 归一、tool_choice 对象→字符串。
- **每账号指纹隔离**：X-Device-Token 按 `provider+uid` 确定性合成（同账号固定、异账号不同、跨 realm 不撞）；导入的共享真 device token 自动拆开；每请求 id（message/trace/b3/traceparent/acp）保持每次新生成。

## 构建
```bash
cd v3
CGO_ENABLED=1 go build ./...
CGO_ENABLED=1 go test -race ./...

# 三平台产物
CGO_ENABLED=1 GOOS=windows GOARCH=amd64 go build -buildmode=c-shared -o dist/workbuddy-v3.0.4.dll .
CC="zig cc -target x86_64-linux-gnu" CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o dist/workbuddy-v3.0.4-linux-amd64.so .
CC="zig cc -target aarch64-linux-gnu" CGO_ENABLED=1 GOOS=linux GOARCH=arm64 go build -buildmode=c-shared -o dist/workbuddy-v3.0.4-linux-arm64.so .
```

## 部署
把对应平台产物放进 CPA 的 `plugins/<os>/<arch>/`（如 `plugins/windows/amd64/workbuddy-v3.0.4.dll`），config 的 `plugins.configs.workbuddy.enabled: true` 即可加载。插件 front 三个 provider：`workbuddy` / `workbuddy-cn` / `codearts`。
