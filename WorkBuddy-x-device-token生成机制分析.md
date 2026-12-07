# `x-device-token` 生成机制分析

> 对象：`native/turing-sdk/build/Release/TuringShieldSDK.dll`（1.84MB）+ `turing_sdk.node`（162KB）
> 方式：静态反汇编（PE 导出/字符串）+ **运行时受控实验**（直接调用 N-API）
> 结论置信度：**结构高置信，加密算法中置信**（XXTEA 密钥不可静态提取）

---

## 0. 核心结论

**`x-device-token` 不是本地生成的 ID，而是服务端实时签发的加密凭证。**

```
本地采集设备信息 → XXTEA 加密 → POST 到 tdid.m.qq.com/tmf
                                        ↓
                              服务端判定 + 签名
                                        ↓
                         返回 JCE 序列化 + XXTEA 加密的 token
                                        ↓
                         拼 "v3:" 前缀 → 放进 x-device-token
```

**最关键的事实**：每次调用都产生**全新 token**，服务端时间戳误差仅 33–160ms（网络 RTT）。这意味着：

- 无法离线伪造（必须联网到 `tdid.m.qq.com`）
- 无法缓存复用超过 5 分钟（服务端签发有效期，见 JS 层 `refreshIntervalMs`）
- 无法通过复制文件获得（本地无任何 token 持久化）

---

## 1. 调用链

```
JS (主进程)
  main/turing-sdk.js
    └ TuringSdkService.performFetchDeviceToken()
        └ binding.fetchDeviceToken({ usingCachedMessage, includesOutdatedMessage,
                                     includesDeviceInfo, timeoutMs })
            ↓
N-API 桥
  turing_sdk.node  (C++, 162KB)
    └ "WorkBuddyTuringSdkFetch" 异步工作队列
        └ TuringShield.Windows::fetchDeviceToken()
            ↓
原生 SDK
  TuringShieldSDK.dll  (C++, 1.84MB)
    导出符号: createTSObject   ← 唯一导出
    内部类:   ?AVITuringShieldImpl@@  /  ?AVITuringShield@TuringShield@@
```

### 1.1 N-API 桥

```js
// native/turing-sdk/index.cjs
module.exports = {
  isSupported() { ... },
  configure(channelId, productName, productVersion, keychainStorageEnabled) {...},
  fetchDeviceToken(options) {...},
};
```

从 `turing_sdk.node` 提取的字符串：

```
configure(channelId) requires an integer channelId
channelId must be a positive integer assigned by T-Sec
Turing SDK channelId cannot change after initialization
Unable to resolve TuringShieldSDK.dll next to the native addon
Unable to load TuringShieldSDK.dll
Turing SDK returned an empty device token
Turing SDK native request was cancelled
WorkBuddyTuringSdkFetch              ← 异步队列名
includesDeviceInfo                   ← 唯一可选参数
TuringShield.Windows
```

**构建路径泄露**：`D:\git\genie\genie\apps\workbuddy-desktop\native\turing-sdk\build\Release\turing_sdk.pdb`

### 1.2 调用参数（JS 层）

```js
const n = {
  usingCachedMessage:      e.usingCachedMessage ?? true,
  includesOutdatedMessage: e.includesOutdatedMessage ?? true,
  includesDeviceInfo:      true,                    // JS 层硬编码 true
  timeoutMs:               this.resolveRequestTimeoutMs(),   // 默认 15e3
};
```

| 参数 | 默认 | 实测影响 |
|---|---|---|
| `usingCachedMessage` | `true` | 是否复用缓存消息 |
| `includesOutdatedMessage` | `true` | 影响第一段是否为空（实测：`true` 时 seg0 长度不变） |
| `includesDeviceInfo` | **强制 `true`** | **决定是否有第 3 段**（`false` 时 token 从 1166→671 字符） |
| `timeoutMs` | 15000 | 超时上限 |

---

## 2. Token 格式（实测解构）

### 2.1 整体结构

```
v3:<base64(段0)>#<段1>#<base64(段2)>
```

实测样本（`includesDeviceInfo: true`）：

```
长度 1166 字符
段数 3
seg[0] b64len=668  declen=497
seg[1] b64len=1    declen=0      ← 空段（分隔符占位）
seg[2] b64len=492  declen=368
```

`includesDeviceInfo: false` 时：

```
长度 671 字符
段数 1
seg[0] b64len=668  declen=497     ← 第 3 段消失
```

### 2.2 段 0 的内部布局（已完全解码）

```
偏移  内容                         说明
────────────────────────────────────────────────────────
0-3   00 00 00 01                  int32 BE = 1（版本号）
                                        ↑ JCE writeInt32 特征
4-9   时间戳(48bit BE)             毫秒级 Unix 时间戳  ← 已验证
                                        ↑ 实测误差 33-160ms
10+   密文                          XXTEA 加密的设备信息
```

**时间戳验证实验**（4 次连续调用）：

| 调用 | 本地时间 (ms) | token 内时间戳 | 差值 |
|---|---|---|---|
| 0 | 1796635183977 | 1796635184137 | **+160ms** |
| 1 | 1796635185656 | 1796635185697 | **+41ms** |
| 2 | 1796635187209 | 1796635187322 | **+113ms** |
| 3 | 1796635188829 | 1796635188862 | **+33ms** |

**差值恒为正且等于网络往返时间** —— 证明时间戳由**服务端**在响应时写入，不是本地生成。

> 定位方法：遍历所有偏移 × 长度组合，`offset=3, len=6` 是唯一与 `Date.now()` 相差 <1 小时的组合。

### 2.3 段 2（签名/凭据）

```
长度在 352 与 368 之间交替（10 次采样：368,368,352,352,368,368,368,352,352,352）
```

352 = 11 × 32，368 = 11.5 × 32 —— **16 字节块对齐**，是 AES 分组密码的典型特征。

静态分析确认 DLL 含：

```
AES-256-CBC iv must be 16 bytes.
AES-256-CBC key must be 32 bytes.
BCryptEncrypt                     ← Windows CNG
```

---

## 3. 生成机制（从 DLL 字符串还原）

### 3.1 关键字符串证据

```c
"compress device token V3 jce failed, msg[%s]"     // JCE 序列化
"xxtea encrypt data failed, msg[%s]"                // XXTEA 加密
"fetch device token V3 failed, msg[%s]"             // 网络请求
"request token error, response code[%d]"            // HTTP 状态
"decompress data is empty"                          // 响应解压
"unknown compression method"                        // zlib/deflate
```

### 3.2 完整流程

```
① 设备信息采集（本地）
   GetAdaptersAddresses        → MAC / 网卡
   EnumDisplayDevicesW         → 显卡 / 显示器
   SetupDiEnumDeviceInterfaces → 硬件设备枚举
   SetupDiGetDevicePropertyW   → 设备属性
   GetDiskFreeSpaceExA         → 磁盘信息
   CoCreateGuid / StringFromGUID2 → GUID
   GetModuleFileNameW          → 进程路径
   NtQueryInformationProcess   → 父进程链

② 组装 JSON（DLL 内置 nlohmann::json）
   字段见 §4

③ JCE 序列化
   "compress device token V3 jce failed"

④ XXTEA 加密
   "xxtea encrypt data failed"

⑤ POST https://tdid.m.qq.com/tmf
   WinHttpOpen / WinHttpOpenRequest / WinHttpSendRequest
   "Failed to send HTTP request"

⑥ 服务端处理
   判定设备风险 + 加时间戳 + 签名

⑦ 响应解密
   "decompress data is empty"  ← 响应也是压缩+加密的

⑧ 拼装返回
   "v3:" + base64(seg0) + "#" + seg1 + "#" + base64(seg2)
```

### 3.3 网络层

```
WinHttpOpen                  ← WinHTTP（不走系统代理设置，除非手动配置）
WinHttpConnect
WinHttpOpenRequest
WinHttpSendRequest
WinHttpReceiveResponse
WinHttpQueryHeaders
WinHttpQueryDataAvailable
WinHttpReadData
WinHttpSetTimeouts
WinHttpSetStatusCallback
```

**重要**：用 **WinHTTP** 而非 WinINet。WinHTTP **默认不使用 IE/系统代理设置**——这解释了为什么第一次抓包时 `tdid.m.qq.com` 的流量没被 mitmproxy 捕获。

### 3.4 上报端点

```c
"https://tdid.m.qq.com/tmf"              // 主接口：取 token
"https://tdid.m.qq.com/event/report"     // 副接口：行为事件上报
```

`/tmf` 推测为 **T**encent **M**obile **F**ingerprint 的缩写。

---

## 4. 采集的字段（从 DLL 字符串提取）

```c
detect_v3         // 检测版本标识
device_ticket     // 设备票据
device_token      // token 本体
uuid              // 设备 UUID
channel           // 渠道号（=109144）
buildno           // 构建号
brand             // 设备品牌
model             // 设备型号
platform          // 平台标识
version           // 版本
pkg               // 包名
mode              // 模式
feature / dfeat   // 特性开关
ext1 / ext2       // 扩展字段
seq               // 序列号
stage             // 阶段
const_info        // 常量信息
hook_detect       // 钩子检测结果
auto_click_flag   // 自动点击标志
auto_click_msg_count // 自动点击消息计数
buddy_tools_dir   // 工具目录
md5               // 校验
apiKey            // API Key（T-Sec 分配给 channelId 的）
```

**Wind 相关**：`dows` 和 `wind` 片段提示运行时拼接 `windows`。

### 4.1 反调试 / 反注入

```c
IsDebuggerPresent
NtQueryInformationProcess       // 检测调试器 / 父进程
K32EnumProcessModules
K32GetModuleFileNameExW
QueryFullProcessImageNameW
ReadProcessMemory               // 扫描内存
Process32FirstW / Process32NextW    // 进程枚举
Thread32First / Thread32Next        // 线程枚举
OpenThread
CreatePrivateNamespaceW / OpenPrivateNamespaceW   // 隔离命名空间
hook_detect                     // 检测 API Hook
AppPolicyGetProcessTerminationMethod
```

`hook_detect` 出现在采集字段里 —— 说明**Hook 检测结果会被上报给服务端**。

### 4.2 加密原语

```c
BCryptEncrypt                                   // Windows CNG
AES-256-CBC iv must be 16 bytes.
AES-256-CBC key must be 32 bytes.
Encryption key is empty.
Data to encrypt is empty.
xxtea encrypt data failed                        // XXTEA
```

内置 RSA 公钥（PEM 片段）：

```
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAtAg68zSoKYYQn13AFxhZO0a0
10h83/sa/u8r7do4u8E4FtBZq1HL5sQK6tM5eO6x/wjMDLSQWy1tZmfnmGUVLBBH9Ofsq
387Nm2sL3IusyH47pO2o6AEsXjJNVkq0jXwuLTBFe117btxtXdZosOt9Tlimknw...
```

推测用于 XXTEA 密钥的 RSA 加密传输。

---

## 5. 实测验证

### 5.1 实验：连续调用观察变化

```js
binding.configure(109144, 'WorkBuddy', '5.12.3', true);

// 连续两次
fetch#1 -> len 1142, head 'v3:AAAAAaJPynAIcld...'
fetch#2 -> len 1142, head 'v3:AAAAAaJPynBJ705...'
```

**两次完全不同**（第 13 字节后全变）。通用前缀 13 字符 = `v3:` + `00000001`（base64 编码后）。

### 5.2 实验：`includesDeviceInfo` 开关

| 参数 | 长度 | 段数 | seg2 |
|---|---|---|---|
| `true` | 1166 | 3 | 352~368 字节 |
| `false` | 671 | 1 | 无 |

**差异约 495 字符 = 段 2 的 base64 展开**。

### 5.3 实验：本地无持久化

扫描 `~/.workbuddy/` 和 `%APPDATA%\WorkBuddy\`：

```
device-id              36B   <MACHINE_GUID>
device-id.machine      36B   同上
login-device-nonce     32B   f14f0185a7fdbc81acc4975e2f8770d1
```

**没有任何 token 文件**。每次必须重新请求服务端。

### 5.4 实验：配置约束

```js
binding.configure(109144, 'WorkBuddy', '5.12.3', true)   // OK
// channelId 非正整数 → 抛错
// 二次 configure 改 channelId → "cannot change after initialization"
```

`channelId: 109144` 来自 `cli/product.json` 的 `turingSdk.channelId`，是 **T-Sec 分配给 WorkBuddy 的固定值**。

---

## 6. 为什么这是最强信号

### 6.1 不可伪造的三个理由

| 特性 | 说明 |
|---|---|
| **服务端签发** | 时间戳由服务端写入，本地无法模拟 |
| **网络强制** | 必须连 `tdid.m.qq.com`，离线拿不到 |
| **无持久化** | 本地无缓存文件，无法复制复用 |

### 6.2 对比 Qimei36

| 维度 | Qimei36 | Turing token |
|---|---|---|
| 生成方 | 本地 DLL | **服务端** |
| 有效期 | 7 天 | **5 分钟** |
| 本地缓存 | `qimei-cache.json` | **无** |
| 可复制性 | 可复制 ID 复用 | **不可复制**（一次性） |
| 位置 | 遥测 body | **模型请求头** |

### 6.3 服务端能验证什么

```
token 里的时间戳 ≈ 收到请求的时间？
  → 判断是否是新鲜签发

同一 channelId 的调用频率
  → 判断是否异常批量

token 完整性（服务端签名）
  → 判断是否被篡改

关联的 hook_detect / auto_click_flag
  → 判断运行环境是否被注入
```

---

## 7. 对"识别非官方客户端"的意义

### 7.1 官方模型请求路径上唯一的设备信号

```
模型请求头（实测）：
  x-device-token    ← Turing，唯一
  x-user-id         ← 可伪造
  authorization     ← 必须真实登录
  ❌ 无 qimei36
  ❌ 无 machineId
  ❌ 无硬件指纹
```

### 7.2 三种可能的风控策略

| 策略 | 特征 | 后果 |
|---|---|---|
| **严格** | 校验 token 有效性 | 非官方客户端直接被拒 |
| **宽松** | 只记录不阻断 | 非官方客户端可用但被标记 |
| **混合** | 无 token 允许但降速/限流 | 只能拿到低优先级 |

从代码观察，客户端是 **fail-open** 的：

```js
catch (e) { this.logger.warn("[auth/state] resolve device token failed, skip: " + e); }
```

所以最可能是**宽松策略**：token 缺失不阻断，但服务端记账。

### 7.3 如果要绕过

需要满足 **全部** 条件：

1. 加载 `TuringShieldSDK.dll`（1.84MB，有反调试）
2. 用 `channelId: 109144` 配置
3. 每次请求前联网到 `tdid.m.qq.com/tmf`
4. 5 分钟内刷新

**任何一步失败，token 就缺失**——这是官方最可靠的识别点。

---

## 8. 未解部分（需要动态调试）

| 项 | 状态 |
|---|---|
| XXTEA 密钥 | 未知（可能硬编码或 RSA 包裹） |
| 段 2 的确切内容 | 未知（352/368 字节，AES 密文） |
| `/tmf` 的请求体格式 | 未知（WinHTTP 绕过系统代理，未抓包） |
| 服务端签名算法 | 未知（在服务端） |
| JCE 字段顺序 | 部分已知（§4） |

**获取方法**：

```
① WinHTTP 层抓包
   - 用 Proxifier / mitmproxy 的 Transparent 模式
   - 或 WinHTTP 代理设置（netsh winhttp set proxy）
   - 或 API Monitor 挂钩 WinHttpSendRequest

② 动态调试
   - x64dbg 断点 createTSObject / fetchDeviceToken
   - 注意 NtQueryInformationProcess 反调试

③ 秘钥提取
   - 内存搜索 "Encryption key is empty" 附近的常量
   - BCryptEncrypt 调用前 dump key 指针
```

---

## 9. 附录：完整实验代码

```js
const path = require('node:path');
const SDK = 'F:\\Program Files\\WorkBuddy\\versions\\5.12.3\\resources\\app.asar.unpacked\\native\\turing-sdk';
const binding = require(path.join(SDK, 'build', 'Release', 'turing_sdk.node'));

(async () => {
  // 必须用 product.json 里的 channelId
  binding.configure(109144, 'WorkBuddy', '5.12.3', true);

  const tok = await binding.fetchDeviceToken({
    usingCachedMessage: true,
    includesOutdatedMessage: false,
    includesDeviceInfo: true,
    timeoutMs: 15000,
  });

  // 解析
  const segs = tok.slice(3).split('#');
  const seg0 = Buffer.from(segs[0], 'base64');
  const version = seg0.readUInt32BE(0);            // 1
  const ts = parseInt(seg0.subarray(3, 9).toString('hex'), 16);  // 毫秒时间戳
  const age = Date.now() - ts;                      // 应为负（服务端时间稍晚）

  console.log({ version, ts, ageMs: age, segCount: segs.length });
})();
```

**输出示例**：

```
{ version: 1, ts: 1796635184137, ageMs: -160, segCount: 3 }
```

---

*复核：`native/turing-sdk/build/Release/TuringShieldSDK.dll` 字符串（`tdid.m.qq.com`、`xxtea`、`jce`、AES-256-CBC 提示）；`turing_sdk.node` 字符串（`WorkBuddyTuringSdkFetch`、`includesDeviceInfo`）；`main/turing-sdk.js`（5 分钟刷新、30s→5min 退避）；`cli/product.json`（`turingSdk.channelId: 109144`）；实验脚本 `probe-turing*.cjs`、`decode-turing.cjs`、`probe-verify.cjs`。*
