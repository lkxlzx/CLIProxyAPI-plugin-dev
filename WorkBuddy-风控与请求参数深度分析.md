# WorkBuddy Desktop 5.12.3 — 风控 / 请求参数 / 指纹 深度分析（第二版）

> 对象：`F:\Program Files\WorkBuddy\versions\5.12.3\resources\app.asar`（解包 12,930 文件）
> 方式：静态审计，未运行客户端、未发起网络请求
> 定位：`cli/dist/codebuddy-lite-wb.mjs`（14.2MB 单文件，主 Agent 运行时）、`main/*.js`（Electron 主进程）
> 本文是第一版报告的**风控专项补充**，重复内容不赘述

---

## 0. 核心发现速览

WorkBuddy 的风控**不是一层，是七层**，且大量规则跑在原生 sandbox 引擎（DLL）里而非 JS：

| 层 | 机制 | 位置 | 失败策略 |
|---|---|---|---|
| L1 | 命令风险分级（safe/low/medium/high/critical） | `codebuddy-lite-wb.mjs` 正则表 | 放行+需确认 |
| L2 | Windows 程序黑名单 + 系统工具策略 | `DEFAULT_WINDOWS_PROGRAM_BLACKLIST` | 禁用 |
| L3 | 文件规则引擎（read/write/delete 三动作） | sandbox-center 原生 | ask |
| L4 | 敏感内容检测（读入 ingress / 外传 egress） | sandbox-center 原生 + 决策中介 | **fail-close** |
| L5 | 模型行为评审（RiskReview，二次模型调用） | `ToolRiskReviewService` | fail-open |
| L6 | 内容审核（昵称等文本） | `POST /v2/as/moderation/text` | **fail-open** |
| L7 | 托管安全中心策略（企业下发） | `clientSecurity` 配置 | 强制覆盖本地 |

> **关键差异**：L4 敏感内容 fail-close（拒绝），L5 评审 fail-open（放行但记审计）。这个不对称是有意设计的——评审模型不可用不能卡死用户，但敏感数据泄露不能赌。

---

## 1. 命令风险分级（L1）

### 1.1 五级定义

```js
function (t) {
  t.SAFE = "safe"; t.LOW = "low"; t.MEDIUM = "medium";
  t.HIGH = "high"; t.CRITICAL = "critical";
}(c || (c = {}));

RISK_PRIORITY = { safe: 0, low: 1, medium: 2, high: 3, critical: 4 };
```

### 1.2 判定顺序（`checkSingleCommandSafety`）

```js
static checkSingleCommandSafety(t) {
  for (let i of q) if (i.test(t)) return { isSafe: true,  requiresApproval: false, riskLevel: c.SAFE };      // ① 安全覆盖
  for (let i of W) if (i.test(t)) return { isSafe: false, requiresApproval: true,  riskLevel: c.CRITICAL };  // ② 致命
  for (let i of Y) if (i.test(t)) return { isSafe: false, requiresApproval: true,  riskLevel: c.HIGH };      // ③ 高危
  for (let i of X) if (i.test(t)) return { isSafe: true,  requiresApproval: true,  riskLevel: c.MEDIUM };    // ④ 中危
  let i = extractCommandName(t.trim());
  if (B.some(t => t.toLowerCase() === i.toLowerCase()))
    return { isSafe: true, requiresApproval: false, riskLevel: c.SAFE };                                     // ⑤ 白名单
  return { isSafe: true, requiresApproval: true, riskLevel: c.LOW, isUnknown: true };                        // ⑥ 未知
}
```

**注意 ①**：`q`（安全覆盖）优先级**高于** CRITICAL，命中即直接 safe。

### 1.3 安全覆盖规则 `q`（2 条）

```js
q = [
  /git\s+restore\s+--staged\b/,   // 只取消暂存，不动工作区
  /git\s+clean\s+-[^\s]*n/,       // dry-run（-n）
]
```

### 1.4 CRITICAL 规则 `W`（26 条）

```js
/rm\s+(-[rf]+|--recursive|--force).*\/(\s|$)/                              // rm -rf /
/rm\s+(-[rf]+|--recursive|--force).*(\/(etc|usr|var|sys|boot|lib)|~\/\*)/
/\bdd\b.*of=\/(dev|sys|boot)/
/\bmkfs\b/
/\bfdisk\b/
/\bparted\b/
/>\s*\/(etc|boot|sys)\//
/crontab\s+-r/
/\buserdel\b/
/\bgroupdel\b/
/DROP\s+DATABASE/i
/\bTRUNCATE\s+TABLE\b/i
/DELETE\s+FROM.*WHERE\s+(1=1|true)/i
/FLUSHALL/i
/FLUSHDB/i
/terraform\s+destroy/
/aws\s+\S+\s+delete\b/
/az\s+\S+\s+delete\b/
/gcloud\s+\S+\s+delete\b/
/git\s+checkout\s+--\s+[.*]/
/git\s+reset\s+--hard/
/git\s+clean\s+-[fdxX]/
/git\s+checkout\s+-[fF]/
/git\s+stash\s+clear/
/git\s+push(\s+[^\s]+)*\s+(-f|--force)(\s|$).*\b(main|master|develop|release|production)\b/
/git\s+push(\s+[^\s]+)*\s+\b(main|master|develop|release|production)\b(\s+[^\s]+)*\s+(-f|--force)(\s|$)/
/git\s+push(\s+[^\s]+)*\s+(--delete)(\s|$).*\b(main|master|develop|release|production)\b/
/git\s+push\s+[^\s]+\s+:(main|master|develop|release|production)\b/
/git\s+branch\s+-[dD]\s+(main|master|develop|release|production)\b/
/git\s+merge\s+.*--force.*\b(main|master|develop|release|production)\b/
```

**设计要点**：保护分支名硬编码为 `main|master|develop|release|production`——其他分支名（如 `prod`、`trunk`）不受此保护。

### 1.5 HIGH 规则 `Y`（28 条）

```js
/^\s*sudo\b/
/^\s*su\s/
/\bchmod\s+777/
/\brm\s+(-[^\s]*r|-[^\s]*R|--recursive)/
/\bshred\b/
/\bwipe\b/
/\btruncate\b.*-s\s*0/
/git\s+branch\s+-D/
/git\s+push(\s+[^\s]+)*\s+(-f|--force)(\s|$)/
/git\s+push(\s+[^\s]+)*\s+(--delete)(\s|$)/
/git\s+push\s+[^\s]+\s+:/
/git\s+filter-branch/
/git\s+filter-repo/
/git\s+worktree\s+(remove|prune)/
/git\s+reflog\s+(delete|expire)/
/git\s+checkout\s+--\s+\S/
/git\s+restore\b/
/git\s+stash\s+drop/
/docker\s+system\s+prune/
/docker\s+volume\s+rm/
/kubectl\s+delete\b/
/kubectl\s+drain\b/
/find\s+.*-delete/
/find\s+.*-exec\s+rm/
/\|\s*xargs\s+(rm|unlink)/
/\brm\s+(?:-[^\s]*\s+)*\S*[*?]/                                       // 通配删除
```

### 1.6 MEDIUM 规则 `X`（43 条，节选）

```js
/find\s+.*-exec\s+(bash|sh|python[0-9]*|perl|ruby|php|node|java)\s/
/find\s+.*-exec\s+.*-c\s/
/find\s+\.\.\/.*-exec/
/\brm\b(?!\s*--help|\s*--version)/
/\bunlink\b/
/\brmdir\b/
/curl.*\|\s*(bash|sh)\b/
/wget.*\|\s*(bash|sh)\b/
/nc\s+-l/  /\bncat\b/  /\btelnet\b/
/>\s*\/(dev|proc)/
/__import__\s*\(/
/eval\s*\([^)]*input/
/exec\s*\([^)]*input/
/git\s+branch\s+-d\b/
/git\s+rm\b/
/git\s+tag\s+-d/
/git\s+checkout\s+-B/
/docker\s+rm\b/  /docker\s+rmi\b/  /docker\s+network\s+rm/
/docker\s+image\s+prune/  /docker\s+container\s+prune/  /docker\s+volume\s+prune/
/podman\s+(rm|rmi)\b/
/rsync.*--delete/
/\bkill\s+-9/  /\bkillall\b/  /\bpkill\b/
/npm\s+(uninstall|remove|rm|un)\b/
/yarn\s+remove\b/  /pnpm\s+(remove|rm)\b/  /pip\s+uninstall\b/
/apt(-get)?\s+(remove|purge|autoremove)/
/yum\s+(remove|erase|autoremove)/  /dnf\s+(remove|erase|autoremove)/
/brew\s+(uninstall|remove|rm)\b/
/cargo\s+uninstall\b/  /gem\s+uninstall\b/  /composer\s+remove\b/
```

### 1.7 白名单 `B`（115 个命令，SAFE）

```
ls dir pwd cd echo cat more less head tail grep find cp mv mkdir touch
chmod chown df du ps top which where type file stat wc sort uniq diff
patch tee xargs env printenv uname whoami hostname date cal bc expr jq
yq sed awk cut tr column tar zip unzip gzip gunzip bzip2 curl wget ssh
scp rsync npm node git python python3 pip pip3 java javac mvn gradle go
cargo rustc gcc g++ make cmake dotnet swift swiftc pnpm bun deno tsx
ts-node npx yarn lerna turbo nx docker kubectl terraform ansible podman
jest mocha vitest pytest phpunit eslint prettier tsc swc gh glab
```

> **注意**：`curl`、`wget`、`ssh`、`scp`、`rsync` 在 SAFE 白名单里。真正的拦截发生在参数层面（如 `curl | bash` 命中 MEDIUM）。

### 1.8 复合命令与交叉分隔符

```js
// 先按 ; & | 分割（尊重引号与反斜杠转义），取最高风险等级
splitCommandRespectingQuotes(t) → [...]
if (E.length > 1) {
  let t = this.checkCrossSeparatorDangerousPatterns(S);
  if (t) return t;
  // 逐个检查，RISK_PRIORITY 取 max
}

static checkCrossSeparatorDangerousPatterns(t) {
  if (/\|\s*xargs\s+(rm|unlink)\b/.test(t))
    return { riskLevel: HIGH, reason: "Pipe to xargs rm/unlink detected - batch deletion" };
  if (/\b(curl|wget)\b.*\|\s*(bash|sh|zsh|ksh)\b/.test(t))
    return { riskLevel: MEDIUM, reason: "Remote script piped to shell detected - please verify source" };
}
```

### 1.9 预处理链（可被绕过的点）

```js
function normalizeCommandPaths(t) {
  return t.replace(/(^|[;&|]\s*)\/[\w/.-]+/g, (t, i) => {
    let n = t.lastIndexOf("/");
    return i + t.substring(n + 1);            // /usr/bin/rm  →  rm
  });
}
function stripRedirections(t) {
  return t.replace(/\d*>>[&]?\d+/g, " ")
          .replace(/\d*>[&]\d+/g, " ")
          .replace(/\d+>>[^\s;|&]*/g, " ")
          .replace(/\d+>[^\s;|&]*/g, " ");
}
function stripHeredocBodies(t) {
  return t.replace(/<<-?\s*['"]?(\w+)['"]?\s*\n[\s\S]*?\n\s*\1(?:\s*$|\n)/gm,
                   (t, i) => `<< ${i}\n${i}\n`);
}
```

**已知弱点**（静态推导，未实测）：
- `normalizeCommandPaths` 只剥离**开头**的绝对路径，`cd / && rm -rf x` 中的 `/` 会被剥离成空，但 `rm -rf x` 仍会命中。
- 只对 `/` 前缀生效，Windows 的 `C:\Windows\System32\rm.exe` 不处理。
- `stripRedirections` 只处理数字 fd 形式，`> /etc/passwd`（无 fd）由 CRITICAL 规则 `/>\s*\/(etc|boot|sys)\//` 兜底。
- 变量展开（`$CMD`、`${X}`）不做解析，`$RM -rf /` 不会命中 `\brm\b`。

### 1.10 WorkBuddy 未知命令策略（`applyWorkBuddyCommandPolicy`）

```js
function checkWorkBuddyWhitelistOrDefault(t, i, n) {
  let c = t.toLowerCase();
  // ① 已知开发工具白名单 I（45 项）
  if (I.has(c)) return { isSafe: true, requiresApproval: true, riskLevel: "low",
                         reason: "WorkBuddy: known development tool - low risk" };
  // ② 未知命令 + 名称含破坏性关键词 → HIGH
  for (let t of F) if (t.test(c)) return { riskLevel: "high", isUnknown: true, ... };
  // ③ 未知命令 + 参数含破坏性词 → HIGH
  if ($.test(i)) return { riskLevel: "high", isUnknown: true, ... };
  // ④ 沙箱已拦截 DELETE 操作 → HIGH
  if (n && n.fileBlockRecords.length > 0) {
    let t = 4;   // actionMask & 4 = DELETE
    if (n.fileBlockRecords.some(i => (i.actionMask & t) != 0))
      return { riskLevel: "high", isUnknown: true,
               reason: `WorkBuddy: unknown command blocked by sandbox with DELETE operations on: ${...}` };
    // 沙箱只拦了非 DELETE 操作 → 自动放行
    return { isSafe: true, requiresApproval: false, riskLevel: "safe", isUnknown: true };
  }
  return { isSafe: true, requiresApproval: true, riskLevel: "low", isUnknown: true };
}
```

**已知开发工具白名单 `I`（45 项）**：

```
nvm fnm rbenv pyenv asdf source mktemp code open xdg-open brew apt apt-get
yum dnf pacman snap flatpak systemctl service launchctl mysql psql redis-cli
mongo mongosh sqlite3 mysqld mysqld.exe postgres pg_ctl initdb mongod
redis-server docker-compose vagrant minikube kind helm trash trash-put ln
install dos2unix unix2dos iconv watchman tmux screen nohup crontab at choco
winget scoop start sc mklink robocopy
```

**破坏性关键词 `F`**：

```js
/\b(rm|del|delete|remove|drop|destroy|purge|wipe|shred|erase|clean|nuke)\b/
/-(rm|del|delete|remove|drop|destroy|purge|wipe|clean)\b/
```

**破坏性参数 `$`**：

```js
/\s+(--delete|--force-delete|--purge|--destroy|--wipe|--erase|--nuke|\bdestroy\b|\bdelete\b|\bpurge\b|\bnuke\b)/
```

> **这是最容易误判的地方**：`I` 里有 `clean`、`trash`、`robocopy`、`mklink`、`sc`、`start`——这些本身是高风险操作，但被归为"已知开发工具 low risk"。

---

## 2. Windows 程序黑名单（L2）

```js
DEFAULT_SYSTEM_TOOL_POLICY = "disabled";
SYSTEM_TOOL_POLICIES = new Set(["disabled", "always_confirm", "auto_execute"]);

DEFAULT_WINDOWS_PROGRAM_BLACKLIST = [
  "wsl.exe", "wslconfig.exe", "wmic.exe", "sc.exe", "reg.exe", "schtasks.exe"
];
SYSTEM_LEVEL_TOOLS = new Set(黑名单.flatMap(t => [t.slice(0, -4), t]));
// → wsl, wsl.exe, wslconfig, wslconfig.exe, wmic, wmic.exe,
//   sc, sc.exe, reg, reg.exe, schtasks, schtasks.exe
```

**默认策略 `disabled`**：这 12 个程序（6 名 × 2 形式）默认**禁止执行**。

被禁的都是典型的"绕过沙箱"工具：
- `wsl.exe` — 在 Windows 沙箱里开 Linux 子系统，绕过文件规则
- `wmic.exe` — WMI 执行，绕过进程监控
- `sc.exe` / `reg.exe` / `schtasks.exe` — 服务/注册表/计划任务持久化
- `wslconfig.exe` — 改 WSL 配置

**程序名规范化**（`normalizeProgramName`）：

```js
let n = 255, c = /^[\p{L}\p{N}._+@-]+$/u;
let S = /^(?:con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\..*)?$/i;   // Windows 保留设备名
// 拒绝：空、超 255、"."、".."、非法字符、保留设备名、结尾带点
// win32 强制补 .exe 后缀
```

---

## 3. 文件规则引擎（L3）

### 3.1 三动作模型

每条规则三个动作，取值 `allow` / `ask` / `deny`：

```js
{ id, source, path, read: "allow", write: "ask", delete: "ask" }
```

平台自有目录预设（`getWorkBuddyProtectedFileRules`）——全部是 `read: allow, write: ask, delete: ask`：

```
目录（17 个）:
  blobs  artifact-index  media-index  sessions  file-history  shell-snapshots
  workspace/sessions  backups  operator-authority  admission  audit-log
  storage  local_storage  assistant-display  user-display
  .migration-history  .workbuddy-sqlite-migrations

文件（9 个）:
  workbuddy.db  workbuddy.db-wal  workbuddy.db-shm
  session-artifacts.json  settings.json  settings.local.json
  device-id  device-id.machine  .policy-cache.json

项目文件模式（3 个）:
  projects/*/*.jsonl  projects/*/*.meta.json  projects/*/*.file-rollback.ndjson
```

> `device-id` 和 `device-id.machine` 在这里出现，说明**本地确实有独立设备 ID 落盘**（第一版未找到生成逻辑，仅能确认文件存在且受保护）。

### 3.2 操作→动作映射

```js
getOperationAction(rule, op) {
  let n = parseFileRuleAction(rule?.action)[op];
  if (n) return n;
  if (op === "read") return rule?.type === "no_access" ? "ask" : "allow";
  return this.isBlockingRule(rule) ? "ask" : "allow";
}
isBlockingRule(t) { return t?.type === "no_access" || t?.type === "read_only"; }
```

### 3.3 沙箱规则引用（`createSandboxRuleRef`）

```js
function createSandboxRuleRef(t, i, n, c) {
  let S = c === undefined ? [t, i, n] : [t, i, n, c];
  return `wb1:${sha256(JSON.stringify(S)).digest("hex")}`;
}
```

规则用 `wb1:` 前缀 + SHA256 标识，便于审计追溯。

### 3.4 安全删除阈值

```js
DEFAULT_SAFE_DELETE_BULK_THRESHOLD = 50;
resolveSafeDeleteRuntimeConfig(t) {
  return {
    enabled:             t?.safeDeleteRuntimeEnabled !== false,
    bulkThreshold:       normalizeSafeDeleteBulkThreshold(t?.safeDeleteBulkThreshold),   // 默认 50
    bulkApprovalEnabled: t?.safeDeleteBulkApprovalEnabled !== false,
  };
}
```

单次删除 **> 50 个文件**触发批量审批。

---

## 4. 敏感内容保护（L4）— 最严格的一层

### 4.1 双方向

| 方向 | 含义 | 触发点 |
|---|---|---|
| `ingress` | 读入 — 工具读取含敏感内容的文件 | `Read` / `Grep` / `Glob` |
| `egress` | 外传 — 工具要把敏感内容发到外部 | `WebFetch` / `WebSearch` / MCP 调用 |

### 4.2 检测结果结构

```js
{
  kind: "detected",
  detectionRef: string,            // 检测 ID，审计用
  plaintexts: string[],            // 命中的敏感明文（去重）
  ruleNames?: string[],            // 命中的规则名
  canProtect?: boolean,            // 是否可加密保护
  policies?: [{ plaintext, askOptions: ["allow_cipher"|"allow_plaintext"|"deny"] }],
  unprotectablePlaintexts?: string[],
  maskedSummary?: string,
}
```

三种状态：`detected` / `clean` / `unsupported`（带 `code`）。

### 4.3 三种决策选项

| 选项 | 含义 | 可用条件 |
|---|---|---|
| `allow_cipher` | 允许，但内容加密后再用 | `canProtect === true` |
| `allow_plaintext` | 允许明文 | policy 允许 |
| `deny` | 拒绝 | 总是可用 |

托管策略预设（`SENSITIVE_RULE_POLICY_PRESETS`）：

```js
{
  all_three:    { askOptions: ["allow_cipher", "allow_plaintext", "deny"] },
  mask_or_deny: { askOptions: ["allow_cipher", "deny"] },
  deny_only:    { action: "deny" },
}
```

### 4.4 ingress 审批流（`ensureSensitiveReadApproved`）

```
检测到敏感内容
  ↓
① 无 detectionId 或 plaintexts 为空 → blocked("invalid_detection_items")   ← fail-close
  ↓
② 按 policies 过滤可选选项，为空 → blocked("sensitive_policy_no_allowed_choice")  ← fail-close
  ↓
③ 会话已授权 allow-original 且明文集匹配 → 直接放行（original-reused）
   会话已授权 allow-and-protect 且加密集匹配 → 直接放行（protection-reused）
  ↓
④ assistedApprovalMode === "silent" 且允许 allow-and-protect → 静默加密放行
  ↓
⑤ 无 sensitiveApprovalPort → blocked("sensitive_approval_unavailable")    ← fail-close
  ↓
⑥ 请求审批（带 plaintexts 明文传给 UI）
   - 超时 → "Sensitive content approval timed out"
   - 用户选 deny → "User denied reading sensitive content"
  ↓
⑦ allow-original → 记住原始授权
   allow-and-protect → 调 sandboxCenterPort.notifyEncryptionChoice() 加密
   - 加密失败 → blocked("sensitive_protection_failed")                  ← fail-close
  ↓
⑧ 审计埋点（audit）：detected → approval-resolved → protection-applied
```

**审计事件**：

```js
appendSensitiveReadAudit(status, detection, session, toolCall, extra) {
  // status: "detected" | "original-reused" | "protection-reused"
  //        | "approval-resolved" | "protection-applied"
  //        | "approval-timeout" | "failure"
  // direction: "ingress"
  // reasonCode: "sensitive-policy-deny" | "invalid_detection_items" | ...
}
```

### 4.5 egress 拦截（`SensitiveEgressGuard.authorize`）

```js
async authorize(t) {
  let n = await this.protectionPolicy?.isEnabled({ sessionId: t.sessionId, signal: t.signal }) ?? false;
  if (!n || !t.inspectionContent.trim() || !this.mediation) return { kind: "allow" };
  let i = await this.egressReusePolicy?.resolveCandidates(t);
  return await this.mediation.authorizeToolEgress(
    i?.length ? { ...t, automaticProtectionEgressCandidates: i } : t
  );
}
```

决策映射：

```js
switch (i.kind) {
  case "pass":
  case "allow-execution":     return { kind: "allow" };
  case "deny":                return i.code === DENIED ? { ...i, safeMessage: BLOCK_MSG } : i;
  case "allow-original":
  case "allow-and-protect":   return { kind: "allow" };
}
```

**拒绝提示语**（回灌给模型）：

```
SENSITIVE EXTERNAL TRANSMISSION REJECTED BY USER - The user explicitly denied this tool request
to transmit sensitive content. The tool was not executed. Do not retry this transmission unless
the user explicitly asks you to.
```

这句话是给模型的行为约束，防止模型反复重试。

### 4.6 检测引擎位置

敏感规则（`private_key`、`AKIA` 等）**不在 JS 里**，在 `vendor/sandbox/5.12.11/` 的原生引擎：

```
vendor/sandbox/5.12.11/
  sandbox-center.exe    sandbox-cli.exe    sandbox_ffi.dll
  tsbx.dll  tsbx_sdk.dll  tsbx_x86.dll  betterleaks.exe
```

`betterleaks.exe` 从命名看是泄漏检测器。规则内容无法从 JS 侧静态提取。

---

## 5. 模型行为评审（L5）— RiskReview

### 5.1 这是"第二次模型调用"

工具执行前，会把工具调用投影（projection）发给一个**评审模型**，由它判断是否放行。这是 WorkBuddy 最重的风控机制。

### 5.2 评审范围（`isToolRiskReviewInScope`）

```js
let O = new Set([
  "Bash", "PowerShell", "Write", "Edit", "MultiEdit",
  "NotebookEdit", "Read", "Glob", "Grep", "WebFetch", "WebSearch",
]);
function isToolRiskReviewInScope(t) { return O.has(t); }
function isToolRiskIdentityInScope(t) {
  return t.source === "mcp" || isToolRiskReviewInScope(t.toolName);
}
```

**MCP 工具全部纳入**（`source === "mcp"` 无条件）。

### 5.3 前置排除条件

```js
if (!I || !O || typeof O.id !== "string" || O.id.length === 0
    || typeof E !== "string" || E.length === 0        // toolCallId
    || !isToolRiskReviewInScope(t.name)
    || O.meta?.parentSessionId                        // 子会话不评审
    || O.meta?.teamId                                 // 团队会话不评审
    || O.meta?.backgroundTask                         // 后台任务不评审
    || !securityReviewGate.isModelBehaviorReviewEnabled(O)) return N;
```

### 5.4 三开关配置

```js
DEFAULT_SECURITY_REVIEW_USER_CONFIG = {
  modelBehaviorReview:    { enabled: false },   // 默认关
  riskContentProtection:  { enabled: false },   // 默认关
  assistedApproval:       { enabled: false },
};

// 自定义规则限制
MODEL_BEHAVIOR_CUSTOM_RULE_MAX_COUNT        = 5;     // 最多 5 条
MODEL_BEHAVIOR_CUSTOM_RULE_MAX_CODE_POINTS  = 300;   // 每条最多 300 字符
```

### 5.5 投影哈希（防篡改）

```js
function prepareToolAction(t, hashFn) {
  if (!hasText(t.toolCallId) || !identityComplete(t.toolIdentity))
    return { status: "incomplete", reason: "identity_missing" };
  let n = t.inputSchemaFingerprint ?? "";
  return {
    status: "prepared",
    action: {
      toolCallId: t.toolCallId,
      toolIdentity: t.toolIdentity,
      inputSchemaFingerprint: n,
      input: t.toolInput,
      actionHash: hashFn({
        identity: ..., input: ..., schemaFingerprint: n
      }),
    },
  };
}
```

工具身份完整性校验：

```js
function identityComplete(t) {
  if (t.source === "builtin") return hasText(t.providerId) && hasText(t.toolName);
  return hasText(t.hostConnectionId) && hasText(t.serverName) && hasText(t.toolName);
}
```

### 5.6 缓存复用条件（全部满足才复用）

```js
q && F && F.lifecycleComplete !== true
  && F.projectionHash          === q                              // 动作哈希一致
  && F.reviewPolicyFingerprint === $                              // 策略指纹一致
  && F.inputSchemaFingerprint  === (t.inputSchemaFingerprint ?? "")  // schema 一致
  && (!F.trustedMcpSource || !t.sensitiveProjectionRequired && ... )  // 可信 MCP 源码
```

策略指纹：

```js
function fingerprintReviewPolicy(hostFacts, customRules = []) {
  let n = normalizeModelBehaviorCustomRules(customRules);
  let c = serialize(hostFacts ?? null) + (n.length > 0 ? serialize(n) : "");
  return sha256(c).digest("hex");
}
```

**含义**：hostFacts（主机事实）或自定义规则变了，所有缓存评审结果立即失效。

### 5.7 决策流转

```
reviewPermission()
  ├── 不在范围内 → { reviewStatus: "not_run", skipReason: "out_of_scope", hostDisposition: 原值 }
  ├── 动作不完整 → { hostDisposition: "deny" }                            ← 硬拒
  ├── 定时执行 + 非 ask → fallbackUnreviewedAction("scheduled_execution")
  ├── ask + 提权 → markCancelled + deny                                   ← 提权必拒
  ├── 敏感投影不可用 → fallbackUnreviewedAction(fail-open)
  ├── 可信 MCP 动作 → fallbackUnreviewedAction("trusted_builtin_code")
  └── 正常 → reviewerClient.review()
        ├── "block" → hostDisposition = "ask"（不是 deny！交给用户）
        └── "allow" → hostDisposition = 原值
```

**关键设计**：评审模型说 `block` 时，宿主处置是 **`ask`** 而非 `deny`——即评审模型只能"降级到人工确认"，不能直接拒绝。唯一的硬拒是 `action_hash_una...`（哈希校验失败）。

### 5.8 可信 MCP 动作白名单

只有满足极严格条件的本地 MCP 才免评审：

```js
function isTrustedMcpAction(toolName, input) {
  switch (toolName) {
    case "widget_guidelines":
    case "read_me":
      return onlyKeys(n, ["modules"]) && (string 或 string[]);
    case "list_installed_plugins":
      return onlyKeys(n, ["type","pluginId"]) && (type 缺省或 "connector");
    case "skill_management":
      return onlyKeys(n, ["action"]) && n.action === "list";
    case "automation_update":
      return n.mode === "list" && onlyKeys(n, ["mode"])
          || n.mode === "view" && onlyKeys(n, ["mode","id"]);
    case "workbuddy_cloud_service":
      return onlyKeys(n, ["action","directory","applicationId"]) && n.action === "inspect";
    case "send_automation_result":
      return onlyKeys(n, ["content"]);
    case "present_files":
      return onlyKeys(n, ["files","cwd","explanation"]) && files 全为非 http URL;
    default:
      return false;
  }
}
```

源头校验（`resolveWorkbuddySource`）：

```js
// 必须同时满足：
//  - hostConnectionId === "connector-proxy"
//  - serverName === hostConnectionId
//  - status === "connected"
//  - scope ∈ {dynamic, internal, sdk}
//  - _workbuddyMcpOrigin !== "custom"
//  - _upstreamUrl / _workbuddyUpstreamOrigin 均未定义
//  - type === "http" && transparent_proxy === true
//  - builtin_tools 包含该工具
//  - URL 必须是 http://127.0.0.1/mcp（无认证、无 query、无 hash）
```

### 5.9 评审模型选型

```js
function selectDeepSeekFlashModel(models) {
  return models
    .map(m => ({ model: m, version: getDeepSeekFlashVersion(m) }))
    .filter(x => x.version !== undefined && !x.model.disabled)
    .sort((a, b) => compareVersionsDescending(a.version, b.version)
                  || a.model.id.localeCompare(b.model.id))[0]?.model;
}
```

**优先选 DeepSeek Flash 系列**（版本号最高者），这是为了压低评审成本——`deepseek-v4.1-flash` 是 x0.03 credits 最便宜的模型。

### 5.10 熔断器

```js
let ax = 2, aM = 6e4;   // 连续失败 2 次，熔断 60 秒

class ReviewerCircuitBreaker {
  recordUnavailable(reason) {
    // 这些不算失败，直接重置：
    if (["reviewer_unable","schema_invalid","timeout","content_filter"].includes(reason))
      return this.recordSuccess();
    if (!isCircuitBreakingFailure(reason)) return;
    this.consecutiveFailures += 1;
    if (this.consecutiveFailures >= ax) this.openUntil = this.now() + aM;
  }
}
function isCircuitBreakingFailure(t) {
  return ["model_unavailable", "authentication_failed",
          "quota_exhausted", "reviewer_error"].includes(t);
}
```

半开探测：`tryAcquire()` 在熔断期内只放一个探针。

### 5.11 错误分类

```js
function classifyReviewerError(t, isTimeout, isCancelled) {
  if (isTimeout)   return "timeout";
  if (isCancelled) return "cancelled";
  if (t instanceof ReviewerModelError) return t.failureReason;
  if (t.name === "AbortError") return "cancelled";
  let S = t.status ?? t.response?.status;
  if (/content[_-]filter/i.test(msg))                        return "content_filter";
  if (S === 401 || S === 403 || /auth|unauthorized|forbidden/i.test(msg))
                                                             return "authentication_failed";
  if (isQuotaExhaustedError(t) || /(?:^|\D)200429(?:\D|$)|无可用的\s*Token\s*额度/i.test(msg))
                                                             return "quota_exhausted";
  if (isInputLengthError(t) || /context.*(?:length|large)|context_length_exceeded|too many tokens/i.test(msg))
                                                             return "context_too_large";
  if (t.name === "ModelUnavailableError" || S === 404 || S === 503
      || /model.*(?:disabled|unavailable|not found)/i.test(msg))
                                                             return "model_unavailable";
  return "reviewer_error";
}
function canRetryReviewer(t) {
  return ["quota_exhausted","authentication_failed","model_unavailable"].includes(t);
}
```

### 5.12 评审成本计量

```js
function getReviewerTotalTokens(t) {
  let i = t?.inputTokens, n = t?.outputTokens;
  // 必须都是非负安全整数才返回 i + n
}
function getReviewerCredit(t) {
  return typeof t === "number" && Number.isFinite(t) && t >= 0 ? t : undefined;
}
```

评审调用的 token 与 credits 都会被记录，**计入用户账单**。

---

## 6. 托管安全中心策略（L7）

企业管理员下发的策略会覆盖本地配置。矩阵结构：

```js
E = ["prompt", "toolCall", "toolResult"];   // 三个通道

I = ["promptInjection", "informationTheft", "harmfulContent", "privacyLeakage",
     "malwareDownload", "maliciousNetwork", "systemDamage", "dangerousExecution"];  // 8 类风险

O = new Set(["ignore", "warn", "requireApproval", "deny", "notApplicable"]);  // 5 级动作
```

**适用性约束**（`N`）：

```js
N = {
  prompt:     new Set(["malwareDownload","maliciousNetwork","systemDamage","dangerousExecution"]),
  toolCall:   new Set(),                                                    // 全部适用
  toolResult: new Set(["malwareDownload","maliciousNetwork","systemDamage"]),
};
```

即：
- `promptInjection` / `informationTheft` / `harmfulContent` / `privacyLeakage` 只在 `toolCall` 通道生效
- `malwareDownload` / `maliciousNetwork` / `systemDamage` 在三个通道都生效
- `dangerousExecution` 在 `prompt` 和 `toolCall` 生效，`toolResult` 不适用

**动作优先级**：

```js
F = { ignore: 0, warn: 1, requireApproval: 2, deny: 3 };
function resolveRuntimeSecurityAction(channel, risks, matrix) {
  let c = "ignore";
  for (let S of risks) {
    let i = matrix[channel][S];
    if (i !== "notApplicable" && F[i] > F[c]) c = i;   // 取最严
  }
  return c;
}
```

**校验**（`isValidManagedRuntimeSecurity`）：

```js
t.enabled === true
  && t.schemaVersion === 1
  && 整数 timeoutMs ∈ [500, 10000]
  && t.failureMode === "open"          // ← 注意：托管层是 fail-open
  && matrix 严格等于三通道 × 八风险
```

**关键点**：`failureMode` 被硬性要求为 `"open"`——托管策略获取失败时**放行**，不阻断。

**路径规范化**（`normalizeManagedPath`）：

```js
S = ["%USERPROFILE%", "%HOMEPATH%", "$env:USERPROFILE", "$env:HOME", "$HOME"];
// 统一转 ~ 前缀；Windows 路径转小写；支持 * 通配后缀
```

**域名校验**（`isValidManagedDomain`）：

```js
"*"           → 合法（全放开）
"*.example.com" → 合法
"*foo.com"    → 非法（星号必须在最前且后接点）
"[::1]"       → IPv6 字面量合法
```

---

## 7. 内容审核（L6）

### 7.1 接口

```
POST {endpoint}/v2/as/moderation/text
Content-Type: application/json
Authorization: Bearer <accessToken>
X-User-Id / X-Enterprise-Id / X-Tenant-Id / X-Domain

{ "text": "<待审文本>", "scene": "nickname" }
```

超时 **8 秒**。

### 7.2 判定逻辑

```js
if (e.status === 200 && t?.code === 0 && t.data) {
  let err = t.data.error?.trim();
  return {
    pass: !(t.data.suggestion === "Block" || err),
    verdict: t.data.verdict ?? t.data.label,
    ...(err ? { error: err } : {}),
  };
}
return { pass: false, verdict: t?.data?.verdict, error: t?.msg };
```

### 7.3 全部降级路径（**全部 fail-open**）

| 情况 | 返回 |
|---|---|
| 文本为空 | `{ pass: true }` |
| celljs 未就绪 | `{ pass: true, error: "celljs not ready" }` |
| 海外版（`isOversea === true`） | `{ pass: true, error: "moderation skipped on overseas" }` |
| 无登录态 | `{ pass: true, error: "no active auth session" }` |
| 无 endpoint | `{ pass: true, error: "no backend endpoint configured" }` |
| HTTP 404 | `{ pass: true, error: "moderation endpoint not deployed (404)" }` |
| 超时（ECONNABORTED/ETIMEDOUT） | `{ pass: true, error: "network_timeout" }` |
| 5xx / ECONNREFUSED / ENOTFOUND / ERR_NETWORK | `{ pass: true, error: "network_error" }` |
| 其他异常 | `{ pass: true, error: message }` |

**海外版直接跳过审核**，这是合规策略的地域差异。

### 7.4 日志泄漏风险

```js
this.logger.info("[ModerationService] response", {
  url, status, scene,
  textLength: n.length,
  textPreview: n.slice(0, 40),     // ← 前 40 字符入日志
  body: t,                          // ← 完整响应体入日志
});
```

审核的文本前 40 字符会写进本地日志。

---

## 8. 工具执行闸门（完整链路）

一次工具调用经过 **14 道检查**：

```js
async doExecuteToolWithHooks(tool, ...) {
  // ① 控制策略
  await this.toolControlPolicy?.assertToolExecutionAllowed(tool.name, {...});
  // ② 会话级拦截
  let W = await (0, s7.uN)(B, tool.name, $);            if (W) return W;
  // ③ 工具级拦截
  let Y = (0, s7.Ly)(B, tool.name, ...);                 if (Y) return Y;
  // ④ 循环检测
  if (await this.toolCallLoopGuard?.checkBeforeExecute(...) === "stop") throw;
  // ⑤ 记录 builtin 调用（风控埋点）
  this.recordToolRiskBuiltinCall(B, tool.name, $);
  // ⑥ PreToolUse 钩子
  Z = await this.toolHookManager.executePreToolUseHooks(...);
  if (!Z.allowed) throw new Ll(tool.name, Z.message || "Operation blocked");
  // ⑦ IDE 输入变换
  // ⑧ 沙箱网络规则
  await this.sandboxWriteRuleGuard?.ensureNetworkAllowed(tool.name, Q, B, S);
  // ⑨ 沙箱读规则（含敏感内容审批）
  await this.sandboxWriteRuleGuard?.ensureReadAllowed(tool.name, Q, B, S);
  // ⑩ 后台写隔离
  let E = await this.bgWriteIsolationGuard?.prepareWrite(tool.name, Q);
  // ⑪ 沙箱写规则
  let O = await this.sandboxWriteRuleGuard?.prepareWrite(tool.name, Q, B, S);
  // ⑫ 记录已执行输入
  this.toolRiskReviewService?.recordExecutedToolInput(B, $, tool.name, Q);
  // ⑬ 最终动作授权（RiskReview）
  await this.authorizeFinalToolAction(tool, n, Q, c, B, $, Z);
  // ⑭ 继承限制 + 敏感外传
  this.enforceInheritedRestrictionDeny(tool, Q, c, B, S);
  await this.authorizeToolEgress(tool, Q, c, B, $);
  // ⑮ 危险工具复核（团队场景）
  let W = reviewAgentHomeDangerousTool({...});
  if (!W.allow) throw new Ll(tool.name, W.reason);
  // → 执行
}
```

团队场景额外复核（`reviewAgentHomeDangerousTool`）：

```js
colleague: ["Bash","PowerShell","Write","Edit","MultiEdit","NotebookEdit"].includes(tool.name)
           && isColleagueMode()
```

---

## 9. 请求参数全量结构

### 9.1 主推理请求（Responses API，默认协议）

WorkBuddy 主 Agent **默认走 Responses API**，不是 Chat Completions：

```js
v = {
  model:                   i,
  instructions:            normalizeInstructions(e.systemInstructions),
  input:                   r,                              // getInputItems(e.input)
  include:                 l,                              // getTools 返回
  tools:                   a,                              // 工具定义数组
  conversation:            e.conversationId,
  previous_response_id:    e.previousResponseId,           // 无 conversationId 时用
  prompt:                  s,                              // getPrompt(e.prompt)
  temperature:             e.modelSettings.temperature,
  top_p:                   e.modelSettings.topP,
  truncation:              e.modelSettings.truncation,
  max_output_tokens:       e.modelSettings.maxTokens,
  tool_choice:             g,                              // getCompatibleToolChoice
  stream:                  t,
  text:                    f,                              // getResponseFormat(outputType, text)
  store:                   e.modelSettings.store,
  prompt_cache_retention:  normalizePromptCacheRetention(...),
  prompt_cache_options:    e.modelSettings.promptCacheOptions,
  context_management:      getContextManagement(e.modelSettings.contextManagement),
  parallel_tool_calls:     e.modelSettings.parallelToolCalls,
  reasoning:               { ...e.modelSettings.reasoning, ...h.reasoning },
  ...h,                                                    // providerData 展开
  ...o.extraBody,                                          // 扩展体
}
```

### 9.2 请求体字段清洗规则链

按顺序应用（`main/server.js`）：

```js
// ① 自定义模型字段清理
class CustomModelFieldCleanupPlugin {
  matches(e) { return e.enableCustomModelCleanup === true; }
  apply(e, t) {
    t.caps?.thinkingLevelMap || (this.collapse(e, "reasoning_effort"), ...);
  }
  collapse(e, t) { (e[t] === "xhigh" || e[t] === "max") && (e[t] = "high"); }
}

// ② SDK 字段清理（总是应用）
class SdkFieldCleanupRule {
  apply(e, t) { delete e.verbosity; delete e.reasoning_summary; }
}

// ③ max_tokens → max_completion_tokens 转换
class MaxTokensFieldRule {
  FALLBACK_COMPLETION_TOKEN_PREFIXES = ["o1","o3","o4","gpt-4.1","gpt-5"];
  apply(e, t) {
    e.max_tokens && !e.max_completion_tokens && this.shouldSwap(t)
      && (e.max_completion_tokens = e.max_tokens, delete e.max_tokens);
  }
  shouldSwap(e) {
    let t = e.caps?.maxTokensField;
    return t === "max_completion_tokens"
        || t !== "max_tokens" && PREFIXES.some(p => e.modelId.startsWith(p));
  }
}

// ④ 推理强度支持性
class ReasoningEffortSupportRule {
  matches(e) { return e.caps?.supportsReasoningEffort === false; }
  apply(e, t) {
    delete e.reasoning_effort;
    if (typeof e.reasoning === "object") {
      delete e.reasoning.effort;
      Object.keys(e.reasoning).length === 0 && delete e.reasoning;
    }
  }
}

// ⑤ thinking effort 映射
hF = ["off","minimal","low","medium","high","xhigh","max"];
class ThinkingEffortTranslatorRule {
  apply(e, t) {
    let n = t.caps?.thinkingLevelMap;
    if (!n) return;
    let r = ["google-generative-ai","google-vertex"].has(t.caps?.api);
    // 按 thinkingLevelMap 翻译，超出范围时向上取最近支持档位，再向下
  }
  clamp(e, n) {
    let r = t.W({ reasoning: true, thinkingLevelMap: n });
    if (r.includes(e)) return e;
    for (let i = hF.indexOf(e) + 1; i < hF.length; i++) if (r.includes(hF[i])) return hF[i];
    for (let i = hF.indexOf(e) - 1; i >= 0; i--)       if (r.includes(hF[i])) return hF[i];
    return r[0] ?? "off";
  }
}
```

### 9.3 Chat Completions 兼容路径

```js
create(e, t) {
  return this._client.post("/chat/completions",
    completions_resolveResourceRequestOptions(t, t => ({
      body: e,
      ...t,
      stream: e.stream ?? false,
      __security: { bearerAuth: true },
    }))
  )._thenUnwrap(t => e.stream ? normalizeChatCompletionStream(t) : t);
}
```

### 9.4 工具调用参数（示例：Bash）

```js
{
  cmd: string,                    // 命令
  workdir?: string,
  shell?: string,
  login?: boolean,
  tty?: boolean,                  // false = plain pipes；true = PTY
  yield_time_ms: 10000,           // 默认 10 秒后让出
  max_output_tokens?: number,     // 1+
}
```

### 9.5 完整请求头（模型请求）

见第一版报告第 4 章。补充两条本次发现：

```js
X-Agent-Runtime:  "local-agent" | "cloud-agent" | "agent-agent"
X-Model-ID:       <模型 ID>
```

CLI 侧常量表：

```js
CONTEXT_COMPACTED_HEADER        = "X-Context-Compacted"
CONVERSATION_ID_HEADER          = "X-Conversation-ID"
SESSION_ID_HEADER               = "X-Session-ID"
CONVERSATION_REQUEST_ID_HEADER  = "X-Conversation-Request-ID"
CONVERSATION_MESSAGE_ID_HEADER  = "X-Conversation-Message-ID"
AGENT_INTENT                    = "X-Agent-Intent"
AGENT_RUNTIME                   = "X-Agent-Runtime"
PRODUCT                         = "X-Product"
IDE_TYPE_HEADER                 = "X-IDE-Type"
IDE_NAME_HEADER                 = "X-IDE-Name"
IDE_VERSION_HEADER              = "X-IDE-Version"
API_KEY_HEADER                  = "X-API-Key"
PRODUCT_VERSION_HEADER          = "X-Product-Version"
CLIENT_VERSION_HEADER           = "X-Client-Version"
CLIENT_PLATFORM_HEADER          = "X-Client-Platform"
CLIENT_PRODUCT_HEADER           = "X-Client-Product"
USER_ID_HEADER                  = "X-User-Id"
PRIVATE_DATA_HEADER             = "X-Private-Data"
DATA_TAG_HEADER                 = "X-Data-Tag"
MODEL_ID_HEADER                 = "X-Model-ID"
AGENT_PURPOSE                   = "X-Agent-Purpose"
```

### 9.6 沙箱 IPC 协议参数

```js
DEFAULT_SANDBOX_CLI_CONFIG = {
  sessionId:              "",
  address:                "",
  connectTimeoutMs:       10000,     // 10s
  requestTimeoutMs:       120000,    // 2min
  heartbeatIntervalMs:    30000,     // 30s 心跳
  heartbeatTimeoutMs:     5000,      // 5s 超时
  autoReconnect:          true,
  maxReconnectAttempts:   3,
  connectRetryIntervalMs: 10,
};

SANDBOX_COMMANDS = {
  PING, OPEN_SESSION, CLOSE_SESSION, DELETE_SESSION,
  RUN_EXECUTABLE, GET_STATISTICS, REPORT_BLOCK_CHOICE,
  PROCESS_WRITE, PROCESS_SEND_KEY, PROCESS_RESIZE, PROCESS_KILL,
  PROCESS_IS_ALIVE, PROCESS_READ_OUTPUT, ATTACH_SESSION, GET_INFO,
  PROCESS_OUTPUT, PROCESS_EXIT, REPORT_EVENT, RECORD_STATISTICS,
  APPEND_USER_CHOICE,
}
```

**沙箱心跳 30s / 超时 5s**，这是第一版没覆盖的一层心跳。

---

## 10. 指纹体系补全

### 10.1 三源合成

```
┌─ Qimei36 ────── 腾讯设备指纹，原生 DLL，7 天缓存
├─ TuringShield ─ T-Sec 风控 token，channelId 109144，5min 刷新
└─ YYB ClickId ── 应用宝渠道归因，注册表读取
        │
        ├──→ X-Device-Id-List: {"qimei36":"...","clickId":"...","mediaCode":"yyb"}
        ├──→ X-Device-Token: <turing token>
        └──→ 遥测事件 qimei36 字段
```

### 10.2 YYB ClickId（本次新增）

```js
class YybClickIdProviderImpl {
  async provide() {
    let e = process.env.CODEBUDDY_YYB_CLICK_ID?.trim();
    if (e) return this._clickId = e;
    if (this._promise) return this._promise;
    if (process.platform === "win32" && isNodeRuntime())
      return this._promise = this._probe(), this._promise;
  }
  async _probe() {
    let name = this.resolveWin32RegValueName();     // 默认 "WorkBuddy"
    let t = await readRegistryValue(name);          // 读注册表
    t && (this._clickId = t, process.env.CODEBUDDY_YYB_CLICK_ID ||= t);
    return t;
  }
}
```

只在 **Windows + Node 运行时** 生效，读注册表值。用于应用宝渠道安装归因。

### 10.3 遥测中的 qimei36

```js
class QimeiEventProcessor {
  async process({ event: t }) {
    if (t.qimei36 || !this.detector) return;
    let i = this.detector.getSync() ?? await this.detector.getAsync?.();
    i && (t.qimei36 = i);
  }
}
```

**所有遥测事件自动附加 qimei36**，只要还没带。

```js
class QimeiEnvDetector {
  readEnv() {
    let t = process.env.CODEBUDDY_QIMEI36?.trim();
    if (!t) {
      this.missingWarned ||= (this.missingWarned = true,
        this.logger.warn(`[QimeiEnvDetector] CODEBUDDY_QIMEI36 missing in env; telemetry qimei36 will be empty for this process`));
      return;
    }
    return t;
  }
}
```

CLI 子进程通过 **环境变量 `CODEBUDDY_QIMEI36`** 拿指纹，不直接调 DLL。

### 10.4 设备头装配（完整）

```js
var ve = "X-Device-Token",
    ye = "X-Custom-Channel-Id",
    be = "X-Device-Id-List",
    xe = "unknown";

class WorkbuddyAuthStateHeaderProvider {
  async provide() {
    let e = { [ye]: xe };                       // X-Custom-Channel-Id: "unknown"
    try {
      let n = await this.authService.getTuringDeviceToken();
      n && (e[ve] = n);                          // X-Device-Token
    } catch (e) { this.logger.warn("[auth/state] resolve device token failed, skip"); }

    let i = this.qimei36Resolver
      ? await this.qimei36Resolver.resolve()
      : process.env.CODEBUDDY_QIMEI36?.trim() || undefined;

    let o = await this.resolveYybClickId();

    i || o
      ? e[be] = JSON.stringify({
          ...(i ? { qimei36: i } : {}),
          ...(o ? { clickId: o, mediaCode: "yyb" } : {}),
        })
      : this.logger.warn("[auth/state] qimei36 unavailable, X-Device-Id-List omitted ...");
    return e;
  }
}
```

**作用域**：只在 `origins()`（官方 endpoint + trustedOrigins）注入。

### 10.5 指纹相关本地文件

| 文件 | 位置 | 内容 |
|---|---|---|
| `qimei-cache.json` | `~/.workbuddy/` | `{qimei36, detectedAt}` |
| `device-id` | `~/.workbuddy/` | 设备 ID（受保护，不可写） |
| `device-id.machine` | `~/.workbuddy/` | 机器级设备 ID（受保护） |
| `.policy-cache.json` | `~/.workbuddy/` | 托管策略缓存 |

---

## 11. 错误脱敏规则

日志/错误摘要统一走 `getSafeErrorSummary`：

```js
function getSafeErrorSummary(error, maxLen = 240) {
  return getErrorMessage(error)
    .replace(/\u001b\[[0-?]*[ -/]*[@-~]/g, "")                    // ANSI 转义
    .replace(/[\u0000-\u001f\u007f]/g, " ")                        // 控制字符
    .replace(/\b(bearer\s+)\S+/gi, "$1[redacted]")                 // Bearer token
    .replace(/\b((?:proxy-)?authorization\s*[:=]\s*)(?:(?:bearer|basic|digest|token)\s+)?[^\s,;]+/gi, "$1[redacted]")
    .replace(/\b((?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|x-api-key|x-access-token|cookie|pass(?:word)?|secret)\s*(?::|=|\s)\s*)[^\s,;]+/gi, "$1[redacted]")
    .replace(/\b(?:sk-[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9_]{8,}|xox[baprs]-[A-Za-z0-9-]{8,}|AKIA[A-Z0-9]{16})\b/g, "[redacted]")
    .replace(/\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g, "[redacted]")   // JWT
    .replace(/([?&](?:token|key|secret|password|signature)=)[^&#\s]+/gi, "$1[redacted]")
    .replace(/\s+/g, " ")
    .trim()
    .slice(0, maxLen);
}
```

**覆盖的凭据类型**：Bearer / Basic / Digest / API Key / Access Token / Refresh Token / Auth Token / Cookie / Password / Secret / OpenAI `sk-` / GitHub `ghp_` / Slack `xox*` / AWS `AKIA` / JWT / URL query 参数。

---

## 12. 风险等级汇总表

| 检查点 | 触发条件 | 动作 | 失败策略 |
|---|---|---|---|
| 命令 CRITICAL | 26 条正则 | 每次确认 | — |
| 命令 HIGH | 28 条正则 | 每次确认 | — |
| 命令 MEDIUM | 43 条正则 | 提示谨慎 | — |
| 命令 LOW/未知 | 不在白名单 | 需确认 | — |
| Windows 黑名单 | 6 程序 × 2 形式 | 禁止执行 | 硬拒 |
| 文件规则 | path + read/write/delete | allow/ask/deny | ask |
| 批量删除 | > 50 文件 | 批量审批 | — |
| 敏感 ingress | 检测命中 | 三选一 | **fail-close** |
| 敏感 egress | 检测命中 | 三选一 | **fail-close** |
| RiskReview | 11 类工具 + 全部 MCP | allow/ask | fail-open |
| 评审模型 block | — | **ask**（不是 deny） | — |
| 动作哈希失效 | hash 校验失败 | deny | 硬拒 |
| 内容审核 | 昵称等文本 | pass/block | fail-open |
| 托管策略 | 企业下发 | 覆盖本地 | **fail-open** |
| PreToolUse 钩子 | 用户脚本 | allow/deny | 阻断 |
| 工具循环 | 重复调用 | stop | 终止 |
| 继承限制 | 父会话规则 | deny | 阻断 |

---

## 13. 值得注意的设计

**1. 七层风控里只有 L4（敏感内容）和 L2（程序黑名单）是 fail-close**

其他全部 fail-open。这意味着：网络断了、评审模型挂了、托管策略拿不到——工具照样执行。安全网只有沙箱本身和敏感内容检测。

**2. 评审模型只能"降级"不能"拒绝"**

```js
let eo = c.action.decision === "block" ? "ask" : O;
```

模型说 block，最终只是弹个确认框。真正的 deny 只有动作哈希校验失败这一条路径。

**3. 命令白名单含高危工具**

`curl`、`wget`、`ssh`、`scp`、`rsync`、`chmod`、`chown` 都在 SAFE 白名单。安全性完全依赖参数层正则和沙箱。

**4. 保护分支名是硬编码的**

`main|master|develop|release|production`。用 `prod`、`trunk`、`stable` 命名的分支不受 `git push -f` 保护。

**5. 敏感检测规则在原生层**

`betterleaks.exe` + `tsbx_*.dll`。JS 侧只能看到决策流程，看不到具体匹配什么。这意味着规则可以**热更新而不改前端**。

**6. 评审调用计入用户 credits**

`getReviewerCredit` 从响应的 `usage.credit` 读取并上报。风控成本转嫁给用户，但优先选最便宜的 DeepSeek Flash。

**7. 托管策略矩阵有严格的通道×风险适用性**

`promptInjection` 只在 `toolCall` 通道有效——因为 prompt 通道里注入检测没意义（模型输出还没发生）。

**8. 审核文本前 40 字符进日志**

`textPreview: n.slice(0, 40)`。昵称审核会留下明文片段。

---

*复核路径：`cli/dist/codebuddy-lite-wb.mjs` 偏移 8440360（命令风控）、8302514（评审范围）、8315000（评审决策）、11313070（安全中心）、6509000（敏感外泄）、11464800（程序黑名单）；`main/server.js` ModerationService 段。*
