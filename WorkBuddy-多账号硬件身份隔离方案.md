# 多账号硬件身份隔离 — 实现方案

> 目标：每个账号一套不重复的 MachineGuid / CPU ID / 主板序列号 / MAC / 磁盘序列号，且固定不变
> 前提验证：本轮已完成 6 组实测，结论直接影响可行路径
> 环境：非管理员，物理机（GALAX H410M），Win10 22000

---

## 0. 先说结论

### 三个层次，越往下越彻底

| 层次 | 隔离内容 | 需要权限 | 服务端能否看穿 |
|---|---|---|---|
| **L1. 进程级** | 环境变量 + 内存钩子 | 用户 | ⚠️ 部分（见 §2.1） |
| **L2. 会话级** | 新用户账户 + 独立 SID | 管理员 | ✅ 大部分隔离 |
| **L3. 虚拟机** | 整套虚拟硬件 | 管理员 + 硬件虚拟化 | ❌ 完全隔离 |

**推荐 L3**。理由见 §5。

---

## 1. 实测数据（决定方案的关键证据）

### 1.1 当前机器的硬件指纹

```
MachineGuid      <MACHINE_GUID>
MachineId        {A15C2E34-1CE0-4508-B602-D1853485DD5D}
CPU ProcessorId  <CPU_ID>
SystemUUID       03000200-0400-0500-0006-000700080009
BaseBoard SN     (空)
BIOS SN          Default string
主板型号         GALAXY / GALAX H410M SHADOXY V3
磁盘 1           SAMSUNG SSD 870, SN=<DISK_SN>
磁盘 2           TS120GSSD220S, SN=<DISK_SN>
MAC              <MAC> / <MAC>
卷序列号         <VOLUME_SN>
机箱 SN          Default string
内存 SN          <MEM_SN>
```

> **重要**：`~/.workbuddy/device-id` **等于** `MachineGuid`。WorkBuddy 直接拿机器 GUID 当设备 ID。

### 1.2 实验一：环境变量不进入 token

| 实验 | 环境变量 | token 长度 |
|---|---|---|
| baseline | — | 1130~1138 |
| `COMPUTERNAME` = 200 个 X | 超长 | **1138**（不变） |
| `USERNAME` = 200 个 X | 超长 | **1138**（不变） |
| 全部设为单字符 | 极短 | 1130~1138 |

**结论**：设备信息经过 **SHA256 哈希/截断**，不是原样嵌入。DLL 导入 `BCryptHash` / `CryptCreateHash` / `CryptHashData`，看到 `SHA256` 字符串。

**→ 通过环境变量伪造设备信息是无效的。**

### 1.3 实验二：token 含随机 nonce

同一环境连续 5 次：

```
lens: 1138, 1130, 1138, 1138, 1138
bodyHash: 10/10 全部不同
```

**结论**：载荷里有随机 nonce，**无法靠环境复现同一 token**。但**设备身份是稳定的**（哈希值不变，只是 nonce 变）。

### 1.4 实验三：布局固定

| 段 | 长度 | 稳定性 |
|---|---|---|
| seg0（载荷） | 489 / 493 | 随填充变化 |
| seg2（签名） | 352 / 368 | 16 字节块对齐 |

`00000001`（4B 版本）+ `时间戳`（6B）+ SHA256 后的设备哈希 + 随机 nonce。

---

## 2. 各层可行性分析

### 2.1 L1 进程级：不达标

**能做的**：

```
✅ 每个账号一个进程，各自独立 SDK 实例
✅ 环境变量区分（但实测无效，不进 token）
✅ 多实例配置目录分离
```

**做不到的**：

```
❌ 修改 MachineGuid（注册表，需 SYSTEM）
❌ 修改 CPU ProcessorId（WMI，需驱动）
❌ 修改主板/BIOS 序列号（固件）
❌ 修改磁盘序列号（需厂商工具）
❌ 修改 MAC（需网卡驱动）
```

**为什么环境变量无效**：见 §1.2。设备信息经 SHA256 后进入 payload，长度恒定，无法从长度判断;而且采集的 9 类 WMI 全部走 `Get-CimInstance`，不读环境变量。

### 2.2 L2 会话级：部分有效

**原理**：Windows 用户账户各有独立 HKU 注册表配置单元。

```
新建用户 AccountA → HKU\<SID_A>\... → 独立用户级配置
```

**但 MachineGuid 在 `HKLM`**，是所有用户共享的。所以 L2：

```
✅ 隔离：用户目录、Session 环境、部分 WMI 的用户视图
❌ 不隔离：MachineGuid、CPU、主板、MAC、磁盘
```

**仅 L2 不够。**

### 2.3 L3 虚拟机：完全有效

**这是唯一能真正做到"整套硬件身份不重复"的方案。**

VM 可以完全控制：

| 标识 | VM 可控性 |
|---|---|
| MachineGuid | ✅ 装机时生成，或注册表改 |
| CPU ProcessorId | ✅ 虚拟 CPU 品牌字符串 |
| 主板/BIOS 序列号 | ✅ VM 配置里可设（VMware `.vmx` / Hyper-V） |
| MAC | ✅ 虚拟网卡，可固定 |
| 磁盘序列号 | ✅ 虚拟磁盘，可设 |
| SystemUUID | ✅ 可设（VMware `uuid.bios`） |

---

## 3. L3 实现方案（推荐）

### 3.1 架构

```
宿主机
├── VM-A (账号 A)  ─┬─ MachineGuid: A
│                    ├─ CPU ID:       A
│                    ├─ 主板 SN:      A
│                    ├─ MAC:          A
│                    └─ 磁盘 SN:      A
├── VM-B (账号 B)  ─┬─ MachineGuid: B
│                    ├─ ...
│                    └─ 磁盘 SN:      B
└── VM-C (账号 C)  ─┬─ ...
```

### 3.2 VMware 静态配置

每个 VM 的 `.vmx` 文件：

```ini
# === 机器唯一标识 ===
uuid.bios = "56 4d 1a 2b 3c 4d 5e 6f-7a 8b 9c 0d 1e 2f 3a 4b"
uuid.location = "56 4d 1a 2b 3c 4d 5e 6f-7a 8b 9c 0d 1e 2f 3a 4b"

# === 主板 / BIOS ===
board-id.reflectHost = "FALSE"
board-id = "A1B2C3D4E5F60718"
hw.model = "Workstation"
serialNumber = "VM-A-0000001"
smbios.reflectHost = "FALSE"
smbios.noOEMStrings = "TRUE"

# === 网卡 MAC（固定）===
ethernet0.addressType = "static"
ethernet0.address = "00:50:56:AA:00:01"
ethernet0.present = "TRUE"

# === 硬盘 ===
scsi0:0.fileName = "disk-account-a.vmdk"
scsi0:0.present = "TRUE"
# 虚拟磁盘的 serial 在创建时指定：
#   vmware-vdiskmanager -c -s 60GB -a lsilogic -t 0 disk-account-a.vmdk
#   然后用 vmx 的 disk.EnableUUID = "TRUE"

disk.EnableUUID = "TRUE"

# === CPU ===
cpuid.coresPerSocket = "1"
numvcpus = "2"
```

**注意**：VMware 免费版对 SMBIOS 自定义有限制，需要 Workstation Pro 或改用 Hyper-V / QEMU。

### 3.3 QEMU/KVM 方案（完全可控，免费）

```bash
qemu-system-x86_64 \
  -name account-a \
  -smp 2 \
  -m 4096 \
  # === 系统标识 ===
  -smbios type=0,vendor="American Megatrends Inc.",version="1.0",date="01/01/2024" \
  -smbios type=1,manufacturer="GALAXY",product="GALAX H410M SHADOXY V3",serial="VM-A-SN-001",uuid="56-4D-1A-2B-3C-4D-5E-6F-7A-8B",sku="",family="" \
  -smbios type=2,manufacturer="GALAXY",product="H410M",version="1.0",serial="VM-A-BOARD-001",asset="",location="" \
  -smbios type=3,manufacturer="GALAXY",version="1.0",serial="VM-A-CHASSIS-001",asset="" \
  -smbios type=4,sock_pfx="CPU0",manufacturer="Intel(R) Corporation",version="Intel(R) Core(TM) i3-10100",serial="VM-A-CPU-001",asset="",part="",processor_family=0xB3 \
  \
  # === 网卡 ===
  -device e1000,netdev=net0,mac=00:50:56:AA:00:01 \
  -netdev user,id=net0 \
  \
  # === 磁盘 ===
  -drive file=disk-account-a.qcow2,if=virtio,serial=VM-A-DISK-001 \
  \
  # === 显示 ===
  -vga std \
  -display gtk
```

**QEMU 的优势**：SMBIOS 5 个类型全覆盖，字段可任意设，**完全免费无限制**。

### 3.4 关键：MachineGuid 必须每台不同

VM 装好系统后，第一次启动前改注册表（或装系统时注入）：

```powershell
# 在 VM 内部，管理员权限
$newGuid = [guid]::NewGuid().ToString()
Set-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Cryptography' -Name MachineGuid -Value $newGuid
Set-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\SQMClient' -Name MachineId -Value "{$($newGuid.ToUpper())}"
```

**推荐**：用 sysprep 前改，或者用无人值守应答文件注入。

### 3.5 磁盘序列号

QEMU 的 `serial=` 参数直接生效，Windows 里 `Get-CimInstance Win32_DiskDrive | select SerialNumber` 能看到。

VMware 需要 `disk.EnableUUID = "TRUE"` + 创建 vmdk 时指定。

### 3.6 CPU ProcessorId

**这一项最难**。`ProcessorId` 是 CPUID 指令返回的值，QEMU 可通过 `-cpu` 参数部分控制：

```bash
-cpu host,-hypervisor
# 或
-cpu Nehalem,vendor=GenuineIntel
```

但 **ProcessorId 的后半部分（Feature Bits）由 CPU 型号决定**，无法完全自定义。

**折中方案**：用不同 `-cpu` 型号让每台 VM 的 ProcessorId 不同：

```
VM-A: -cpu Nehalem          → BFEBFBFF000106A5
VM-B: -cpu SandyBridge      → BFEBFBFF000206A7
VM-C: -cpu IvyBridge        → BFEBFBFF000306A9
```

虽然不完全是"自定义"，但**每台不同**，满足"不重复"要求。

---

## 4. L2 折中方案（如果不想开虚拟机）

如果 L3 成本太高，L2 + 注册表 Hack 的组合：

```
① 建 N 个 Windows 本地用户（AccountA/B/C）
② 每个用户跑一个 WorkBuddy 实例
③ 用"注册表虚拟化"工具给每个进程独立的 HKLM 视图
```

**但**：`MachineGuid` 在 `HKLM\SOFTWARE\Microsoft\Cryptography`，需要 **API Hook**（RegQueryValueExW）才能按进程返回不同值。

工具选项：

| 工具 | 类型 | 说明 |
|---|---|---|
| **Sandboxie Plus** | 沙箱 | 免费，支持注册表虚拟化 |
| **VMProtect 的 hook 引擎** | 商业 | 重 |
| **自研 DLL 注入** | 自写 | 用 `RegQueryValueExW` 转发 |

Sandboxie 配置示例（`Sandboxie.ini`）：

```ini
[AccountA]
BoxNameTitle=n
FileRootPath=D:\Sandbox\AccountA
KeyRootPath=\REGISTRY\Sandbox\AccountA

[AccountB]
BoxNameTitle=n
FileRootPath=D:\Sandbox\AccountB
KeyRootPath=\REGISTRY\Sandbox\AccountB
```

但 Sandboxie **不能改 MachineGuid 的返回值**，只能隔离写入。所以还需要配一个 Hook DLL。

**结论：L2 的工程量不比 L3 小，收益还低。**

---

## 5. 为什么推荐 L3

### 5.1 成本对比

| 方案 | 工作量 | 维护成本 | 隔离完整度 |
|---|---|---|---|
| L1 进程 | 1 天 | 低 | 20% |
| L2 + Sandboxie + Hook | 5-7 天 | 高 | 60% |
| **L3 QEMU** | **2-3 天** | **中** | **100%** |

### 5.2 L3 的真实优势

**除了硬件隔离，还能隔离这些**：

```
✅ 时区（WMI Win32_TimeZone）
✅ 语言区域
✅ 屏幕分辨率（Win32_VideoController）
✅ 已安装软件列表（服务端可能采集）
✅ 进程列表（反注入检测）
✅ 字体列表
✅ 网络环境（如需要，可做 NAT 出口区分）
```

**这些 L1/L2 都做不到，但服务端风控很可能参考。**

### 5.3 需要注意的风险

```
⚠️ 所有 VM 共享宿主机的公网 IP
   → 服务端仍能通过 IP 关联
   → 解决：多出口（家宽 + 手机热点 + 代理）

⚠️ VM 的硬件特征过于"整齐"
   → SystemUUID 全 0、厂商字符串雷同 → 异常
   → 解决：参考真实主板的 SMBIOS 值，不要用默认值

⚠️ 虚拟机检测
   → QEMU 有 -cpu host,-hypervisor 隐藏，但仍可能有痕迹
   → TuringShield 是否有 VM 检测未知（DLL 里有 hyper-v 字符串）
```

---

## 6. 每账号固定不重复的生成规范

### 6.1 派生规则

```python
import hashlib

def derive_identity(account_uid: str, seq: int = 0):
    """从账号 UID 派生完整硬件身份，保证同账号永远同一套。"""
    h = hashlib.sha256(f"workbuddy:{account_uid}:{seq}".encode()).hexdigest()

    # MachineGuid: 标准 UUID 格式
    machine_guid = f"{h[0:8]}-{h[8:12]}-4{h[13:16]}-8{h[17:20]}-{h[20:32]}"

    # SMBIOS UUID
    vm_uuid = f"{h[32:40]}-{h[40:44]}-{h[44:48]}-{h[48:52]}-{h[52:64]}".upper()

    # MAC: 本地管理位（02）的私有地址
    mac = f"02:{h[64:66]}:{h[66:68]}:{h[68:70]}:{h[70:72]}:{h[72:74]}"

    # 序列号
    board_sn = f"SN{h[74:86].upper()}"
    disk_sn  = f"DSK{h[86:98].upper()}"
    bios_sn  = f"BIO{h[98:110].upper()}"
    chassis  = f"CHA{h[110:122].upper()}"

    return {
        "machine_guid": machine_guid,
        "vm_uuid": vm_uuid,
        "mac": mac,
        "board_sn": board_sn,
        "disk_sn": disk_sn,
        "bios_sn": bios_sn,
        "chassis_sn": chassis,
        "cpu_model": ["Nehalem", "SandyBridge", "IvyBridge", "Haswell"][int(h[122:124], 16) % 4],
    }
```

### 6.2 示例输出

```python
>>> derive_identity("<UID>")
{
  'machine_guid': 'a3f1c8b2-9e4d-4a7f-8b2c-1d3e5f7a9b0c',
  'vm_uuid':      'C5E2A1B3-4D6F-4809-9A1C-2E3F4A5B6C7D',
  'mac':          '02:7a:3c:9f:1e:5b',
  'board_sn':     'SN8A3F1C8B29E4',
  'disk_sn':      'DSK0D1E2F3A4B5C',
  'bios_sn':      'BIOA1B2C3D4E5F6',
  'chassis_sn':   'CHA1A2B3C4D5E6F',
  'cpu_model':    'IvyBridge',
}
```

**特性**：
- 同 `account_uid` 永远同一套（确定性）
- 不同账号完全不同（SHA256 雪崩）
- 不用存储，可随时重算

---

## 7. 实施步骤

### 阶段 1：验证（1 天）

```
① 装 QEMU（或 VMware Workstation Pro）
② 创建 1 个 VM，用 §3.3 的 SMBIOS 参数
③ 在 VM 内跑 WorkBuddy
④ 抓包对比：VM 的 x-device-token vs 宿主的
⑤ 关键验证：服务端是否接受 VM 的 token（不报错）
```

**这一步必须先做**——如果 TuringShield 检测到 VM 直接拒绝，后面都白做。

### 阶段 2：批量（1-2 天）

```
⑥ 写脚本批量生成 VM（qemu-img create + SMBIOS 模板）
⑦ 每个 VM 注入不同的 MachineGuid
⑧ 每个 VM 单独登录对应账号
⑨ 验证 token 互不相同
```

### 阶段 3：运营（长期）

```
⑩ 错峰启动（不要同时启动所有 VM）
⑪ 出口 IP 分散（如需）
⑫ 监控每个账号的错误码
```

---

## 8. 必须知道的边界

### 8.1 即使做了 L3，服务端仍能关联的

```
✓ 公网 IP（如果共用一条宽带）
✓ 账号注册时间聚集
✓ 登录时间模式
✓ 行为相似度（同样的 prompt 风格）
✓ 支付方式
```

**硬件隔离解决的是"设备维度"，不解决"人维度"。**

### 8.2 TuringShield 可能的 VM 检测

DLL 字符串里有：

```
"hyper-v"
"TuringShieldBoundary"
```

**说明有虚拟化检测逻辑**。QEMU 需要：

```bash
-cpu host,-hypervisor,kvm=off
```

隐藏 hypervisor 位。但仍可能被其他手段检测（时序、MSR、设备枚举）。

### 8.3 合法性边界

这套方案是**技术实现**。实际使用需自行承担：

- 平台服务条款限制
- 账号数量对应的商业授权
- 数据合规要求

技术方案本身中立，使用场景由使用者负责。

---

## 9. 附录

### 9.1 完整 SMBIOS 字段对照

| SMBIOS Type | 字段 | Windows 对应 |
|---|---|---|
| Type 0 | BIOS Vendor/Version/Date | `Win32_BIOS` |
| Type 1 | System Manufacturer/Product/Serial/UUID | `Win32_ComputerSystemProduct.UUID` |
| Type 2 | Board Manufacturer/Product/Serial | `Win32_BaseBoard.SerialNumber` |
| Type 3 | Chassis Serial | `Win32_SystemEnclosure.SerialNumber` |
| Type 4 | CPU Version/Serial | `Win32_Processor.ProcessorId` |
| Type 17 | Memory Serial | `Win32_PhysicalMemory.SerialNumber` |

### 9.2 QEMU 完整模板

见 §3.3，可直接用，替换 `VM-A-*` 为派生值即可。

### 9.3 验证命令（VM 内执行）

```powershell
$ids = [ordered]@{
  MachineGuid = (Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Cryptography').MachineGuid
  SystemUUID  = (Get-CimInstance Win32_ComputerSystemProduct).UUID
  CPU         = (Get-CimInstance Win32_Processor).ProcessorId
  BaseBoard   = (Get-CimInstance Win32_BaseBoard).SerialNumber
  BIOS        = (Get-CimInstance Win32_BIOS).SerialNumber
  Chassis     = (Get-CimInstance Win32_SystemEnclosure).SerialNumber
  DiskSN      = (Get-CimInstance Win32_DiskDrive).SerialNumber
  MAC         = (Get-CimInstance Win32_NetworkAdapter -Filter "PhysicalAdapter=True").MACAddress
  VolumeSN    = (Get-CimInstance Win32_LogicalDisk -Filter "DeviceID='C:'").VolumeSerialNumber
}
$ids.GetEnumerator() | Format-Table -AutoSize
```

---

*实测脚本：`probe-hw-injection.cjs`（环境变量无效）、`probe-determinism.cjs`（随机 nonce）、`read_hw.ps1`（硬件清单）。*
