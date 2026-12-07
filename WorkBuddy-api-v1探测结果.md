# api-v1 域探测结果

> 探测时间：2026-12-08 07:30
> 账号：个人账号
> 范围：`apis.json` 中 `category=api-v1` 的 122 条只读路由

---

## 0. 结论

**`/api/v1/*` 的 107 条里，102 条是本地回环接口，不是网关 API。**

```
404   103
raw    13   ← 有价值的部分
biz     3
OK      3
```

真正可用的只有 **6 个**（3 OK + 3 有价值的 raw）。

---

## 1. 为什么 107 条全 404

这些路径是**桌面客户端本地 daemon 的内部接口**，跑在 `127.0.0.1` 上，不是 `www.workbuddy.cn`：

```
/api/v1/daemon/*            daemon 生命周期
/api/v1/pty/*               终端
/api/v1/fs/*                文件系统
/api/v1/git/*               Git 操作
/api/v1/process/*           进程管理
/api/v1/plugins/*           插件管理
/api/v1/jobs/* / runs/*     任务
/api/v1/channels/*          IM 通道
/api/v1/team/*              团队消息
/api/v1/health / info / metrics
```

**探测器的局限**：它按 `host_hint` 统一打 `www.workbuddy.cn`，但这些接口在 `127.0.0.1:<随机端口>`。

要探这些得先拿到本地 daemon 端口（客户端日志里有）。

---

## 2. 真正可用的 6 个

### 2.1 记忆系统（3 个）

| 方法 | 路径 | 结果 | 响应 |
|---|---|---|---|
| GET | `/api/memory/profile` | **OK** | 返回 `foryou_prompt` 长文本（用户画像） |
| GET | `/api/memory/global/summary` | **OK** | `{"summary":"","generated_at_unix_ms":0,"storage_version":0}` |
| GET | `/api/memory/global/curate` | biz `11501` | 接口活，需 `task_id` |
| GET | `/api/memory/global/dream` | biz `11501` | 同上 |

**`/api/memory/profile` 内容量很大**——返回了一整段用户画像（工作背景、技术栈、项目路径等），是服务端对账号的画像。

### 2.2 推荐系统（2 个）

| 方法 | 路径 | 结果 | 响应 |
|---|---|---|---|
| GET | `/api/v1/artifact-recommend/v1/home/queries` | **200 + code:0** | 推荐提问列表（含中英文） |
| GET | `/api/v1/artifact-recommend/v1/home/scenes` | **200 + code:0** | 场景模板（创作文档等，含 prompts） |

**注意**：这两个返回 200 且 `code:0`，但我的分类器标成 `raw`，因为响应体结构不是标准 `{code,msg,data}`（缺 `msg`）。

实际结构：

```json
// home/queries
{"code":0,"data":{"source":"recall","model":"beh_2026-12-04-r3",
 "items":[{"id":"q877","source":"generated-rank",
           "zh":{"title":"...","prompt":"..."},
           "en":{"title":"...","prompt":"..."}}]}}

// home/scenes
{"code":0,"data":{"scenes":[{"id":47,"name":"创作文档","mode":"working",
 "plugins":[{"id":0,"name":"workbuddy-docx","marketplaceName":"workbuddy-builtin"}],
 "prompts":["..."]}]}}
```

**这两个是可接入的**——首页推荐和场景模板。

### 2.3 BuddyOne（2 个）

| 方法 | 路径 | 结果 | 响应 |
|---|---|---|---|
| GET | `/api/v1/copilot/account/buddyone/status` | **OK** | `{"joined":false}` |
| GET | `/api/v1/copilot/account/buddyone/apps` | **OK** | 应用列表 |

---

## 3. 值得注意的发现

### 3.1 `/api/memory/profile` 是服务端用户画像

返回的 `foryou_prompt` 字段包含完整画像：

```
**工作背景**
用户是 Go 开发者/工程师，负责维护 CLIProxyAPI 的 workbuddy-plugin...
开发宿主为 Windows + Go 1.26.3 + Zig 0.16.0...
```

**这说明服务端会基于对话内容生成用户画像并持久化**。隐私上值得注意。

### 3.2 推荐模型是行为模型

```json
{"source":"recall","model":"beh_2026-12-04-r3"}
```

`beh_` 前缀 + 日期 = 行为模型版本。推荐内容是服务端按行为生成的。

### 3.3 本地接口清单很有价值

虽然网关打不通，但那 102 条**本地 daemon 接口**列出来是一份完整的客户端能力清单：

```
pty 终端控制     /api/v1/pty/:id/{input/send,output,resize}
文件系统          /api/v1/fs/{list,search,stat,watch,mkdir,move}
Git 操作          /api/v1/git/{status,diff,commit,push,pull,stage}
进程控制          /api/v1/process/{list,start,signal/send}
插件管理          /api/v1/plugins/{enable,disable,reload,validate,marketplaces}
任务调度          /api/v1/jobs/{events,prefs,resumable,resume}
团队消息          /api/v1/team/messages/{send,read,unread}
通道管理          /api/v1/channels/:type/:instanceId/{start,stop,qr}
```

**这也解释了为什么插件不需要实现这些**——它们是客户端本地能力，走 `127.0.0.1` 的 JSON-RPC，与网关 API 完全两套。

---

## 4. 可接入评估

| 接口 | 价值 | 工作量 | 建议 |
|---|---|---|---|
| `/api/memory/global/summary` | 记忆摘要 | 低 | 可选 |
| `/api/v1/artifact-recommend/v1/home/scenes` | 场景模板，可做首页 | 中 | **推荐** |
| `/api/v1/artifact-recommend/v1/home/queries` | 推荐提问 | 中 | **推荐** |
| `/api/v1/copilot/account/buddyone/status` | BuddyOne 状态 | 低 | 可选 |
| `/api/memory/profile` | 用户画像 | — | **不建议**（隐私） |

---

## 5. 探测器改进点

当前 `probe_apis.py` 按分类统一用 `host_hint`，导致本地接口全部 404。改进方向：

```python
# 增加本地接口探测模式
LOCAL_PREFIXES = ('/api/v1/daemon', '/api/v1/pty', '/api/v1/fs', '/api/v1/git',
                  '/api/v1/process', '/api/v1/plugins', '/api/v1/jobs',
                  '/api/v1/channels', '/api/v1/team', '/api/v1/health')
# 从客户端日志提取 127.0.0.1:<port>，用 --local-host 传入
```

但**本地接口对插件没意义**——插件是 c-shared 运行在 CPA 宿主里，不是 WorkBuddy 桌面进程，拿不到那些端口。

---

## 6. 一句话总结

`api-v1` 域**没有遗漏的重要网关接口**。能用的 6 个里，真正值得接的是两个推荐接口（首页场景 + 推荐提问）。

其余 102 条是客户端本地能力，插件层面不需要也不应该碰。
