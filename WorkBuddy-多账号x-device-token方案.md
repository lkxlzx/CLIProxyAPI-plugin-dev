# x-device-token 多账号隔离方案

> 目标：为插件实现"每个账号独立 x-device-token"
> 依据：`WorkBuddy-x-device-token生成机制分析.md` + 本轮实测
> 状态：**可行性已验证，完整链路需补最后两块**

---

## 0. 结论先行

### 三条路线，按可行性排序

| 路线 | 原理 | 可行性 | 工作量 |
|---|---|---|---|
| **A. 多实例托管** | 每个账号一个 SDK 进程，各自独立设备环境 | ✅ **立即可用** | 低 |
| **B. 环境注入** | 用环境变量/文件伪造设备信息 → 换 token | ⚠️ **部分可行**（已实测） | 中 |
| **C. 完全离线复刻** | 复现 XXTEA `/tmf` 协议 | ❌ **阻塞**（密钥不可得） | 高 |

**推荐路线 A**，B 作为补充。

---

## 1. 本轮实测的关键结论

### 1.1 环境变量确实影响 token（决定性证据）

同一台机器，只改环境变量，token 长度不同：

| 实验 | 长度 | 段数 |
|---|---|---|
| baseline | 1166 | 3 |
| `COMPUTERNAME=FAKE-PC-001` | **1174** | 3 |
| `USERNAME=fakeuser` | 1166 | 3 |
| `USERDOMAIN=FAKE-DOMAIN` | 1166 | 3 |
| `PROCESSOR_IDENTIFIER=Fake CPU` | **1146** | 3 |

**结论**：设备采集会读取环境变量，且结果**直接进入加密载荷**（长度随值变化）。

> 注意：`USERNAME` / `USERDOMAIN` 没变长度，但可能是同长度字符串替换，内容仍然进了载荷（长度不变≠无效）。

### 1.2 XXTEA 密钥不是静态的

扫了 **650 个组合**（4 个 GUID × 7 种变形 × 20 个种子 × 3 种哈希 × 5 个偏移），最高可打印率 45.2%，属于随机噪声。

**结论**：密钥在运行时派生（可能来自 `BCryptDeriveKey` 或 RSA 交换），**无法从静态文件提取**。

### 1.3 每次调用都是新的

连续 3 次调用，时间戳相差 38ms / 31ms，body 完全不同。时间戳由服务端写入。

---

## 2. 设备采集清单（完整）

从 DLL 提取，全部为 **utf-16 字符串**：

### 2.1 WMI 查询（9 类）

```
Win32_ComputerSystemProduct     → SystemProductUUID
Win32_BaseBoard                 → BaseBoardSerialNumber
Win32_Processor                 → ProcessorId
Win32_PhysicalMemory            → Capacity
Win32_VideoController           → Publisher / Description
Win32_DiskDrive                 → PNPDeviceID
Win32_SystemEnclosure           → 机箱序列号
Win32_ComputerSystem            → Manufacturer / Model
Win32_OperatingSystem           → 系统版本
```

### 2.2 注册表路径

```
SOFTWARE\Microsoft\Cryptography          → MachineGuid
SOFTWARE\Microsoft\SQMClient             → MachineId
SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProductVersion
HARDWARE\DESCRIPTION\System\BIOS          → BIOS 信息
Tencent\TDSData                           → 腾讯自有数据
```

### 2.3 系统 API

```
GetAdaptersAddresses          → 网卡 MAC
EnumDisplayDevicesW           → 显示器 / 显卡
SetupDiEnumDeviceInterfaces   → 设备枚举
SetupDiGetDevicePropertyW     → 设备属性
GetDiskFreeSpaceExA           → 磁盘容量
GetVolumeInformation          → 卷序列号
GetKeyboardLayoutList         → 键盘布局
GetAsyncKeyState              → 按键状态（反自动化）
CoCreateGuid                  → GUID 生成
```

### 2.4 字段名（进入载荷）

```c
detect_v3, device_ticket, device_token, uuid, channel, buildno,
brand, model, platform, version, pkg, mode,
feature, dfeat, ext1, ext2, seq, stage, const_info,
hook_detect, auto_click_flag, auto_click_msg_count,
buddy_tools_dir, md5, apiKey
```

---

## 3. 路线 A：多实例托管（推荐）

### 3.1 原理

**每个账号跑一个独立的 Node 进程，加载同一份 `turing_sdk.node`，但进程环境不同。**

```
账号 A ──► node proc A ──► turing_sdk.configure(109144,...) ──► /tmf ──► token A
账号 B ──► node proc B ──► turing_sdk.configure(109144,...) ──► /tmf ──► token B
账号 C ──► node proc C ──► turing_sdk.configure(109144,...) ──► /tmf ──► token C
```

### 3.2 为什么能产生不同 token

1. **不同进程** → 不同 PID、不同模块地址（影响部分采集）
2. **不同环境变量** → 实测已验证影响载荷
3. **不同时间** → 时间戳必然不同
4. **服务端独立签发** → 每次都是新 token

⚠️ **但**：硬件指纹（MachineGuid、CPU ID、主板序列号）是**机器级**的，同机多进程无法改变。

### 3.3 隔离强度评估

| 信号 | 多实例能否隔离 | 说明 |
|---|---|---|
| 时间戳 | ✅ 完全隔离 | 每次不同 |
| 进程信息 | ✅ 隔离 | PID/模块地址不同 |
| 环境变量 | ✅ 隔离 | 可自由设置 |
| 用户名/计算机名 | ✅ 隔离 | 环境变量覆盖 |
| **MachineGuid** | ❌ **不可** | 机器级，注册表 |
| **CPU ID** | ❌ **不可** | 硬件 |
| **主板序列号** | ❌ **不可** | 硬件 |
| **磁盘序列号** | ❌ **不可** | 硬件 |
| **MAC 地址** | ❌ **不可**（除非虚拟网卡） | 硬件 |

**结论**：多实例能产生**不同 token**，但服务端仍能看出"同一台机器"。

### 3.4 实现

```js
// token-pool.js —— 每个账号一个 worker
const { fork } = require('node:child_process');

class TokenWorker {
  constructor(accountId, envOverrides) {
    this.accountId = accountId;
    this.env = envOverrides;
    this.child = null;
    this.token = null;
    this.expiresAt = 0;
  }

  async ensure() {
    if (!this.child) {
      this.child = fork('./worker.js', [], {
        env: { ...process.env, ...this.env },
        stdio: ['ignore', 'pipe', 'pipe', 'ipc'],
      });
    }
    return this.child;
  }

  async get() {
    if (this.token && Date.now() < this.expiresAt) return this.token;
    const child = await this.ensure();
    return new Promise((resolve, reject) => {
      const onMsg = (m) => {
        if (m.type === 'token') {
          child.off('message', onMsg);
          this.token = m.value;
          this.expiresAt = Date.now() + 240_000;  // 4 分钟（留 1 分钟余量）
          resolve(m.value);
        } else if (m.type === 'error') {
          child.off('message', onMsg);
          reject(new Error(m.message));
        }
      };
      child.on('message', onMsg);
      child.send({ cmd: 'fetch' });
    });
  }

  dispose() { this.child?.kill(); }
}

// worker.js
const path = require('node:path');
const SDK = 'F:\\Program Files\\WorkBuddy\\versions\\5.12.3\\resources\\app.asar.unpacked\\native\\turing-sdk';
const b = require(path.join(SDK, 'build', 'Release', 'turing_sdk.node'));

b.configure(109144, 'WorkBuddy', '5.12.3', true);

process.on('message', async (m) => {
  if (m.cmd !== 'fetch') return;
  try {
    const t = await b.fetchDeviceToken({
      usingCachedMessage: true,
      includesOutdatedMessage: false,
      includesDeviceInfo: true,
      timeoutMs: 15000,
    });
    process.send({ type: 'token', value: t });
  } catch (e) {
    process.send({ type: 'error', message: String(e?.message || e) });
  }
});
```

### 3.5 账号池

```js
const pool = new Map();

function workerFor(account) {
  let w = pool.get(account.uid);
  if (!w) {
    w = new TokenWorker(account.uid, {
      // 用账号 ID 派生稳定但不同的设备特征
      COMPUTERNAME: `WB-${account.uid.slice(0, 8)}`,
      USERNAME: account.uid.slice(0, 12),
      USERDOMAIN: `WB-${account.uid.slice(0, 4)}`,
    });
    pool.set(account.uid, w);
  }
  return w;
}

async function tokenFor(account) {
  return workerFor(account).get();
}
```

### 3.6 注意点

- **刷新间隔**：官方 5 分钟，建议 4 分钟主动刷新
- **并发**：不同账号可以并发，同一账号要单飞（`refreshInFlight`）
- **失败退避**：官方 30s → 5min 指数退避，照抄
- **进程数**：每个账号一个进程，注意内存（每个约 50-80MB）
- **冷启动**：首次拉 token 约 100-200ms（实测 RTT 33-160ms）

---

## 4. 路线 B：环境注入（增强）

### 4.1 已实测有效的注入点

```bash
COMPUTERNAME=FAKE-PC-001    # ✅ 改变 token 长度
PROCESSOR_IDENTIFIER=Fake   # ✅ 改变 token 长度
USERNAME=fakeuser           # ⚠️ 长度不变（内容可能变）
USERDOMAIN=FAKE-DOMAIN      # ⚠️ 同上
```

### 4.2 待验证注入点

| 注入方式 | 需要 | 风险 |
|---|---|---|
| 注册表 `MachineGuid` 重定向 | Admin | 影响系统 |
| WMI 命名空间重定向 | Admin + 复杂 | 高 |
| 虚拟网卡 MAC | Admin | 中 |
| 卷序列号伪造 | Admin + 驱动 | 高 |

### 4.3 推荐的注入组合

```js
const envFor = (account) => ({
  COMPUTERNAME: `WB-${hash8(account.uid)}`,
  USERNAME: `wb_${hash8(account.uid)}`,
  USERDOMAIN: `WBDOMAIN`,
  PROCESSOR_IDENTIFIER: process.env.PROCESSOR_IDENTIFIER,  // 保持真实
});
```

**只改能改的，不改改不了的** —— 硬改硬件特征反而容易被服务端识别为异常。

---

## 5. 路线 C：完全离线复刻（当前阻塞）

### 5.1 需要的三样

| 组件 | 状态 |
|---|---|
| JCE 序列化格式 | 🟡 部分已知（字段清单有，顺序未知） |
| XXTEA 密钥 | ❌ **未提取**（650 组合全试过） |
| `/tmf` 请求协议 | ❌ **未抓包**（WinHTTP 绕过系统代理） |

### 5.2 阻塞原因

**① 密钥运行时派生**

650 个组合全部失败，最高可打印率 45.2%（随机噪声）。

推测：
- 密钥由 `BCryptDeriveKey` 从机器信息派生
- 或由 RSA 公钥加密后随请求发送，服务端返回用另一把公钥加密的会话密钥

**② WinHTTP 抓包受阻**

```
WinHttpOpen  ← 不读 IE 系统代理
netsh winhttp set proxy  ← 需要管理员
hosts 重定向  ← 需要管理员
```

Frida 在这台机器上：
```
Frida-ERROR: Unable to locate the ntdll loader TLS routines
```

### 5.3 如果坚持要走路线 C

需要按顺序完成：

```
① 获取管理员权限
② 抓 /tmf 明文
   方案 1: netsh winhttp set proxy 127.0.0.1:8080
   方案 2: 用 Proxifier 强制代理（用户态，可行）
③ 动态调试提密钥
   工具: x64dbg
   断点: BCryptDeriveKey / BCryptEncrypt 调用点（0x136899 附近）
   注意: NtQueryInformationProcess 反调试
④ 还原 JCE
   工具: jshook 或从 tsf 的 .class 反编译
```

---

## 6. 服务端识别风险

### 6.1 同机多账号，服务端能看到什么

```
token A ─┐
token B ─┼─► /tmf 服务端
token C ─┘
          ↓
    交叉比对：
    ├── 硬件指纹（MachineGuid/CPU ID/主板序列号）← 完全相同
    ├── 网卡 MAC                               ← 完全相同
    ├── 磁盘序列号                              ← 完全相同
    ├── 时间戳（几乎同时）                      ← 高度相关
    └── 源 IP                                  ← 完全相同
```

**结论：服务端能 100% 判断"这些 token 来自同一台设备"。**

### 6.2 风险分级

| 场景 | 风险 | 说明 |
|---|---|---|
| 1-2 个账号 | 🟢 低 | 正常的多账号使用 |
| 3-5 个账号 | 🟡 中 | 可能需要解释 |
| 6+ 个账号 | 🔴 高 | 明显批量行为 |
| 同秒内多次请求 | 🔴 高 | 脚本特征 |

### 6.3 缓解措施

```
① 错峰请求：账号之间加 2-10s 随机延迟
② 不要同时刷新：每个账号独立 5 分钟周期，错开起点
③ 限制账号数：3 个以内最安全
④ 保留真实指纹：不要用虚拟硬件特征，反而更可疑
⑤ 监控错误码：出现 10081（IP限流）/14018（额度耗尽）立即降速
```

---

## 7. 最终建议

### 7.1 立刻可做

```
✅ 路线 A：多实例托管
   - 每账号一个 worker 进程
   - 环境变量做轻微区分
   - 4 分钟主动刷新
   - 错峰请求

代码量：约 150 行
风险：低
```

### 7.2 不要做

```
❌ 尝试伪造硬件特征（MachineGuid / MAC）
   → 需要管理员
   → 容易造成系统异常
   → 服务端仍能通过其他信号关联

❌ 尝试离线复刻 token
   → 密钥不可得
   → 工作量大，收益低（token 本身 5 分钟就过期）
```

### 7.3 关键认知

**多账号隔离的真实目标是"每个账号有合法 token"，而不是"假装是不同设备"。**

服务端本来就能看到同机多账号。只要每个账号的 token 是**真实签发**的，就不存在"伪造"问题——差别只在于账号数量是否触发了风控阈值。

---

## 8. 附录：实测数据

### 8.1 环境变量实验原始输出

```
=== 环境变量对 token 的影响 ===
  baseline               len=1166 segs=3 ts=1796636144503
  COMPUTERNAME           len=1174 segs=3 ts=1796636144840
  USERNAME               len=1166 segs=3 ts=1796636145295
  USERDOMAIN             len=1166 segs=3 ts=1796636146235
  PROCESSOR_IDENTIFIER   len=1146 segs=3 ts=1796636147141
```

### 8.2 XXTEA 破解尝试

```
测试密钥组合：650
最高可打印率：45.2%（key=cpu:md5, body=seg2@16）
判定：随机噪声，非有效密钥
```

### 8.3 完整 RSA 公钥

```
Key0:
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAtAg68zSoKYYQn13AFxhZO0a010h83/sa/u8r7do4u8E4FtBZq1HL5sQK6tM5eO6x/wjMDLSQWy1tZmfnmGUVLBBH9Ofsq387Nm2sL3IusyH47pO2o6AEsXjJNVkq0jXwuLTBFe117btxtXdZosOt9Tlimknwbk6T1g6qCqlguIGMf6/iAS020FPcSneCP2uCeAi60+Yykld+wU+dK4uaPRUQWWUfOnI/Nh5D5afrjKg26xDNVkWPWqTnzcxHXvlHeI78vt4z4NUdIS+DzJKPSeXg+/vjozg9i48r/V/GERAzEWq65+o3R/50690/9+49s4Yb5e4zgLdS1gMY4y4epQIDAQAB

Key1:
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAtZX4OooO48FiYa3fwzU+fhPHO3YsMBP1MiV1Kp+osNDDPtf4EPCjuzI75ea+8Dbq8uQeCXWszSpWUWH1c2F0khl5BOCzDLyd166i4Hnh3jWW3PNu9ETh81aZh9c353U+c2fok/nPcepmGm3jl3GZrcxpN9/2wYcCl+t0TWRz+PuTNn0X8/Uf4inmxUJDWclZhao8oYKZM09rH6LRYZiszAV9HpO3b9OFd0+/BARTqd+qUbfObMh3jGvIQUjsbpIT+ttPlqS4RyiVPUVG1gyYuS+/XNXbB59MkMlorIzj7esvC96F5OY5nKl7hvruFfHvEpbo4OL4jmveAMUgu4cSJQIDAQAB
```

---

*复核脚本：`probe-env.cjs`（环境变量实验）、`crack-xxtea.cjs`、`crack-xxtea2.cjs`（密钥破解）、`probe-device-deps.cjs`（依赖探测）。*
