# lynet 详细使用手册

> 版本 v1.0.34 · 适用于 Go 客户端 / 服务端与 Android 客户端
>
> 语言：简体中文 · [English](MANUAL_EN.md) · [Русский](MANUAL_RU.md) · [日本語](MANUAL_JA.md) · [Français](MANUAL_FR.md)
>
> 快速概览见 [README.md](README.md)；与同类软件的对比见 [COMPARISON.md](COMPARISON.md)。

本手册是面向实际操作的完整参考：从安装、组网到命令、配置、管理页和故障排查。第一次使用建议先看「快速上手」一节，遇到问题时直接查「故障排查」。

---

## 目录

1. [核心概念](#1-核心概念)
2. [安装](#2-安装)
3. [快速上手：3 分钟组网](#3-快速上手3-分钟组网)
4. [命令参考](#4-命令参考)
5. [配置文件详解](#5-配置文件详解)
6. [四种连通方式与中继](#6-四种连通方式与中继)
7. [Web 管理界面](#7-web-管理界面)
8. [场景教程](#8-场景教程)
9. [故障排查](#9-故障排查)
10. [安全与隐私](#10-安全与隐私)
11. [附录](#11-附录)

---

## 1. 核心概念

lynet 是一个**直连优先的虚拟局域网（VPN）**工具。它用 TUN 虚拟网卡把分散在不同地点的机器放进同一个 IP 网段（`10.88.0.0/16`），节点之间优先建立 UDP 直连，直连不通时可选中继。

理解下面几个概念，后面的内容和排障都会清晰很多：

| 概念 | 说明 |
| --- | --- |
| **心跳服务器 / 协调服务器** | 只负责节点注册、虚拟 IP 分配、地址交换、打洞信令和中继配置下发。默认不传输你的业务数据。 |
| **虚拟 IP** | 加入网络后分配给你的 `10.88.x.y` 地址。节点之间用这个地址互相访问，与物理位置无关。 |
| **直连（P2P）** | 两个节点之间直接建立加密 UDP 通道，流量不经过任何第三方机器。 |
| **打洞（NAT traversal）** | 位于不同私网后的节点，通过同时向对方发包在 NAT 上打开通路的过程。Intrernet 上绝大多数家用/企业网络都需要。 |
| **公网 IP 节点** | 自身有公网 IP 且 UDP 监听端口固定的节点（如云服务器）。其他节点可直接访问它，无需打洞。 |
| **中继** | 直连失败时，由另一台在线节点（客户端中继）或服务端（服务器中继）转发加密信封。服务端中继不解密。 |
| **端到端加密** | X25519 密钥交换 + HKDF-SHA256 + AES-256-GCM。即使走服务器中继，服务端也看不到明文。 |
| **节点身份** | 由 X25519 密钥对标识，持久化在 `identity.json`；重装保留该文件即可保留虚拟 IP 和身份。 |

**数据路径示意**：

```
节点 A ──加密 UDP 直连── 节点 B          （默认，最优）
节点 A ──客户端中继 X── 节点 B          （A/B 直连不通，X 都能连）
节点 A ──服务器中继─── 节点 B          （对称 NAT / CGNAT 兜底）
```

---

## 2. 安装

### 2.1 Windows 客户端（Go 无界面版，推荐）

1. 从 Release 下载 `lynet-client-windows-go-headless.zip`，解压到任意目录。
2. 编辑 `install.bat` 顶部（如需换服务器）：
   ```bat
   set "SERVER=203.0.113.100:7788"
   ```
3. **右键 `install.bat` → 以管理员身份运行**。

安装脚本会自动完成：向服务端领取网络密钥 → 生成节点配置 → 创建 Wintun 虚拟网卡 `lynet`（MTU 1400）→ 分配虚拟 IP → 放行 ICMP / UDP 7789 入站 → 注册 SYSTEM 计划任务（开机自启 + 每 5 分钟守护）。

**验证**：以管理员身份打开 PowerShell：

```powershell
lynet status
lynet ip
```

**卸载**：右键 `uninstall.bat` → 以管理员身份运行。默认保留配置与身份；彻底清理用：

```powershell
powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig
```

> 卸载脚本不会删除 Wintun 虚拟网卡（避免误删另一套客户端的网卡）。需要时在设备管理器中移除 `lynet` 适配器。

### 2.2 Linux 客户端（amd64 / arm64）

从 Release 下载 `lynet-client-linux-amd64.tar.gz` 或 `lynet-client-linux-arm64.tar.gz`，解压后：

```bash
cd lynet-client-linux-*
sudo bash install.sh client -s 203.0.113.100:7788
```

自建服务端且关闭了 `open_join` 时需指定密钥：

```bash
sudo bash install.sh client -s <服务器IP>:7788 -k <网络密钥>
```

安装脚本会创建内核 TUN 网卡 `lynet`、分配虚拟 IP、注册 `lynet` systemd 服务（`Restart=always`）、优化 UDP 缓冲区。

**验证**：`lynet status` / `lynet peers` / `lynet ip`

**卸载**：`sudo bash uninstall.sh`

### 2.3 自建服务端（可选）

需要完全私有的网络时，在一台有公网 IP 的 Linux 主机上：

```bash
cd server/linux
sudo bash install.sh server
```

安装脚本会生成随机网络密钥、写入 `/etc/lynet/server.json`、注册 `lynet-server` systemd 服务、放行 7788 TCP+UDP 与 19999 TCP、设置虚拟网段 `10.88.0.0/16`。安装结束会打印网络密钥和 Web 管理地址。

指定端口或密钥：

```bash
sudo bash install.sh server -p 7788 -k <自定义密钥>
```

### 2.4 Android 客户端

下载 `lynet-android-v1.0.34.apk` 安装。首次打开输入服务器地址和网络密钥即可加入。APK 使用 debug 签名，仅供内部安装使用。

---

## 3. 快速上手：3 分钟组网

以两台机器为例（A：Windows，B：Linux），都用默认公共心跳服务器：

**第 1 步：两台机器各装客户端**（见第 2 节）。

**第 2 步：在 A 上查看本机虚拟 IP**：

```powershell
lynet ip
```

输出类似 `10.88.0.5`。

**第 3 步：在 A 上查看节点列表**：

```powershell
lynet peers
```

应能看到 B 及其虚拟 IP（如 `10.88.0.6`）。「直连」列显示「是」表示隧道已建立。

**第 4 步：互相访问**：

```powershell
ping 10.88.0.6
ssh user@10.88.0.6
```

从此 A 访问 B 的任意端口，和在同一局域网内完全一样。

> 如果 `peers` 里对端一直显示「否」，先跳到 [第 9 节故障排查](#9-故障排查)。多数情况是防火墙或对称 NAT 导致，可在管理页选择中继解决。

---

## 4. 命令参考

### 4.1 客户端命令

不带参数运行 `lynet` 会进入交互式命令行，输入 `help` 查看可用命令。

| 命令 | 作用 |
| --- | --- |
| `lynet start` | 启动后台节点 |
| `lynet stop` | 停止后台节点 |
| `lynet restart` | 重启后台节点 |
| `lynet status` | 查看本机状态：虚拟 IP、服务端连通性、在线节点数、最近错误 |
| `lynet peers` | 列出对端：虚拟 IP / 平台 / 版本 / 是否直连 / RTT / 中继来源 |
| `lynet ip` | 只输出本机虚拟 IP（适合脚本调用） |
| `lynet init [参数]` | 生成配置文件（一般安装脚本已自动完成） |
| `lynet version` | 显示版本 |
| `lynet run` | 前台运行（由系统服务调用，用户不需要手动执行） |
| `lynet` | 进入交互式命令行 |

`init` 子命令支持的参数：

| 参数 | 说明 |
| --- | --- |
| `-server <host:port>` | 服务端地址 |
| `-secret <密钥>` | 网络密钥 |
| `-name <名称>` | 节点名称 |
| `-mode tun\|proxy` | 运行模式 |
| `-socks <地址>` | 代理模式下 SOCKS5 监听地址 |
| `-listen <端口>` | 本地 UDP 监听端口（默认 7789） |
| `-iface <名称>` | TUN 设备名 |
| `-notray` | 无托盘（无界面）运行 |
| `-forward <映射>` | 端口映射，多个用逗号分隔 |
| `-config <路径>` | 指定配置文件路径（全局参数） |

**交互式命令**：进入 `lynet` 后可用 `status` / `peers` / `ip` / `start` / `stop` / `restart` / `version` / `help` / `exit`。

### 4.2 服务端命令

| 命令 | 作用 |
| --- | --- |
| `lynet-server status` | 服务状态 + 在线节点数 |
| `lynet-server nodes` | 节点表（ID / 名称 / 虚拟 IP / 平台 / 版本 / 在线状态） |
| `lynet-server start` | 启动服务（systemd） |
| `lynet-server stop` | 停止服务 |
| `lynet-server restart` | 重启服务 |
| `lynet-server logs [行数]` | 查看最近日志（默认 50 行） |
| `lynet-server version` | 显示版本 |
| `lynet-server run [-config 路径]` | 前台运行（由 systemd 调用） |

---

## 5. 配置文件详解

### 5.1 客户端配置

Windows：`C:\ProgramData\lynet\lynet.json`；Linux：`/etc/lynet/lynet.json`。身份密钥在同级目录的 `identity.json`。

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `server` | — | 服务端地址 `host:port`（TCP/UDP 同端口） |
| `secret` | — | 网络密钥，需与服务端一致 |
| `name` | 计算机名 | 节点名称 |
| `mode` | `tun` | `tun`（虚拟网卡）或 `proxy`（SOCKS5 代理） |
| `listen` | `7789` | 本地 UDP 监听端口；0 为随机 |
| `mtu` | `1400` | MTU，两端需一致；底层以太网 MTU 1500 时不要超过 1420 |
| `fast_mode` | `true` | 只加密认证报文头、载荷不加密，CPU 占用低；`false` 恢复全程 AES-GCM |
| `raw_mode` | `true` | 与同样支持明文的对端协商后关闭全部加密认证；否则自动回退到 fast_mode |
| `aggressive_punch` | `true` | 激进打洞：端口预测 + 随机扫描 + prflx 回包确认，对称 NAT 的必要手段 |
| `blocked_ports` | `[9993]` | 禁止经 TUN 转发的端口，防止与其他组网工具形成环路 |
| `exclude_networks` | `172.16/12,10.147/16,10.242/16` | 不作为打洞候选的网段，防止隧道套隧道 |
| `lan_networks` | `[]` | 额外视为同局域网的网段，打洞时优先选择 |
| `forwards` | `[]` | 代理模式端口映射，如 `13389=10.88.0.2:3389` |
| `socks` | — | 代理模式 SOCKS5 监听地址 |
| `token` | 自动生成 | 服务端下发的节点所有权令牌，**不要手动修改** |
| `migration_seq` / `migration_target` | — | 心跳服务器迁移状态，自动维护 |

> 修改配置后需 `lynet restart` 生效。`token` 和身份文件是节点所有权凭证，重装时保留它们即可保留虚拟 IP。

### 5.2 服务端配置

位置：`/etc/lynet/server.json`。

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `secret` | 安装时生成 | 网络密钥，客户端必须一致 |
| `listen` | `:7788` | 监听地址，TCP + UDP 同端口 |
| `cidr` | `10.88.0.0/16` | 虚拟网段，不要与现有网络重叠 |
| `advertise` | 自动推断 | 对外通告地址，NAT 后需手动指定公网 IP |
| `state_path` | `/var/lib/lynet/state.json` | 状态持久化路径 |
| `admin_listen` | `127.0.0.1:19999` | Web 管理页监听地址 |
| `open_join` | `true` | 是否允许凭服务器地址自动领取密钥；关闭后客户端需用 `-k` 指定 |
| `lease_ttl_hours` | `168`（7 天） | 租约有效期；离线超时回收 IP；负数表示永不回收 |

> 修改后 `lynet-server restart` 生效。若要开放 Web 管理页到公网，把 `admin_listen` 改为 `0.0.0.0:19999`，**务必先设置强密码**。

---

## 6. 四种连通方式与中继

管理页节点表的「中继」列提供四种方式，按优先级从高到低：

| 选项 | 含义 | 适用场景 |
| --- | --- | --- |
| **直连（禁用中继）** | 永不走中继，覆盖全局兜底开关 | 双方网络条件好，追求最低延迟 |
| **★ 服务器中继 / 指定客户端节点** | 固定走所选中继 | 直连不通时的明确选择 |
| **跟随默认** | 服从全局「默认服务器中继」开关 | 让网络自动适应，管理省心 |

**四种连通方式**：

1. **直连**：服务端只交换地址与打洞信令。双方同时打洞（prflx 端点回传 + 端口预测 ±8 + IPv6 辅助通道），延迟最低。
2. **客户端中继**：指定一台两端都能连通的在线节点转发。适用于 A↔B、B↔C 通但 A↔C 不通的拓扑。中继节点两端需 **v1.0.18 或更高**。
3. **服务器中继**：服务端按 `LYR`/`LYF` 信封纯转发，不解密。适用于双方都是对称 NAT / CGNAT 的情况。
4. **默认服务器中继**：全局开关，直连失败且无显式中继时自动兜底。

**v1.0.34 关键行为**：把中继改回「直连（禁用中继）」后，服务端立即丢弃残留中继包，无需等待心跳或缓存过期——取消即刻断流。中继配置的任何变更都会递增 `RelayEpoch` 随心跳下发，客户端收到后立刻清空本地路由缓存。

**公网 IP 节点免打洞**：有公网 IP 且 UDP 监听端口固定（默认 7789）的节点，服务端会随心跳下发其公网端点，其他节点把它作为最高优先级候选直接发包，无需等待打洞会合时隙。

---

## 7. Web 管理界面

自建服务端后访问 `http://<服务器IP>:19999`。**首次打开需创建管理员账号密码**；15 分钟无操作后需重新输入密码（换取 `lynet_reauth` cookie）才能执行敏感操作。

管理页有三个标签页：

### 7.1 节点管理

- **排序**：状态、名称、虚拟 IP、平台、版本、公网地址、加入时间、最近在线、中继共 9 列均可点击排序。点击切换升序 ▲ → 降序 ▼ → 取消；虚拟 IP 按数值排序，版本按数值感知排序（`1.0.9 < 1.0.33`）。
- **重命名 / 改 IP / 禁用 / 删除**：勾选节点后操作。删除节点立即释放虚拟 IP；客户端 10 秒内热更新。
- **批量释放 IP**：勾选多个节点后批量释放，地址回归 IP 池。
- **中继下拉**：为单个节点选择四种中继方式之一。
- **全局开关**：「默认服务器中继」开关控制兜底行为。
- **最后加入的三台设备**名称以红 / 绿 / 蓝高亮，便于识别新设备。

### 7.2 双向撮合日志

记录每对节点尝试打洞的路径、端点、轮次和成功方式，以及 prflx 端点回传情况。排查「为什么这两个节点没直连」时第一站就是这里。

### 7.3 服务器迁移

需要重新输入管理员密码验证身份，然后下发新的心跳服务器地址 `IP[:端口]`（未填端口用服务端监听端口）。配置持久化在 `state.json`。客户端收到迁移指令后会重新领取密钥、清状态、向新服务器注册。连不上原服务器时，客户端会从内置发现页解析备用地址并走同一流程。

> 管理端只能看到节点元数据，无法解密任何业务流量。

---

## 8. 场景教程

### 8.1 异地办公室组网

两地各一台 Linux 服务器（有公网 IP 更佳），各自装客户端连同一个心跳服务器。装完后互相 `ping` 对端虚拟 IP 即可。若一台有公网 IP，会自动成为其他节点优先直连的目标。

### 8.2 访问内网机器的某个端口（代理模式）

某些场景不适合装 TUN 网卡（无 root 权限、容器环境），可用 `proxy` 模式配合端口映射：

```json
{
  "mode": "proxy",
  "socks": "127.0.0.1:1080",
  "forwards": ["13389=10.88.0.2:3389"]
}
```

这样本机 `127.0.0.1:13389` 会转发到网络中 `10.88.0.2` 的 3389 端口。

### 8.3 防止与其他组网工具形成环路

如果底层已经跑着 ZeroTier / Docker 等 overlay 网络，务必保留默认的 `blocked_ports: [9993]` 和 `exclude_networks`，否则对方的 overlay 地址可能被当成打洞候选，形成「隧道套隧道」的流量环路。

### 8.4 服务器迁移

在管理页「服务器迁移」标签，重新输入管理员密码后填写新服务器地址。所有在线客户端会收到迁移指令并自动切换到新服务器。需要在旧服务器下线前完成，否则客户端会走内置发现页寻找新地址。

### 8.5 批量部署 Windows 客户端

用 `lynet-client-windows-go-headless` 一键包：改好 `install.bat` 的 `SERVER` 一行后静默部署。脚本以 SYSTEM 权限注册计划任务，无窗口无托盘，崩溃后 5 分钟内自动恢复。

---

## 9. 故障排查

### 9.1 快速决策树

```
lynet status 是否显示已连接服务端？
├─ 否 → 检查服务器地址、网络连通、防火墙、服务端是否在线
└─ 是 → lynet peers 里对端「直连」是否为「是」？
    ├─ 是但 ping 不通 → 检查系统防火墙 / ICMP / TUN 网卡
    └─ 否 → 是否双方都是对称 NAT / CGNAT？
        ├─ 是 → 管理页选「服务器中继」或开全局兜底
        └─ 否 → 看「双向撮合日志」定位打洞失败原因
```

### 9.2 常见问题

**Q：没有公网 IP / 在 NAT 后面能用吗？**
能，这正是设计目标。客户端主动连服务端，通过打洞直连对端，不需要开放入站端口。

**Q：`lynet peers` 一直显示「否」？**
双方都是对称型 NAT（部分 4G/5G、企业出口）时纯 P2P 无法打洞。在管理页为该节点选「服务器中继」即可连通。

**Q：有 IP 但 ping 不通对端？**
检查系统防火墙是否放行 ICMP 和 `lynet` 网卡。Windows 安装脚本会自动放行；全新系统若被划为「公用网络」需手动改为「专用」。

**Q：显示直连但 ping 不通？**
看 `lynet peers` 的 RTT 是否有值、「对端地址」列是否有值。「直连否 + 地址空」表示从未建立过 active 路径（回包一次都没收到），多是对称 NAT 回包路径问题；此时用中继最稳妥。

**Q：服务端会不会看到我的流量？**
默认不会，服务端只处理注册、心跳、地址交换。即使显式选服务器中继，服务端也只转发加密信封，无法解密。

**Q：心跳服务器挂了会怎样？**
已建立的直连不受影响（数据不经过服务器）；服务端恢复后节点自动重新注册。

**Q：和 ZeroTier / Tailscale 冲突吗？**
不冲突，lynet 用独立虚拟网卡。唯一风险是网段重叠，改服务端 `cidr` 即可。

**Q：服务端日志显示「请求解析失败」？**
确认客户端与服务端版本兼容；旧客户端字段缺失时使用带 `default` 的新版服务端。

### 9.3 收集诊断信息

报问题时请附上：

```powershell
lynet version
lynet status
lynet peers
```

Windows 日志：`C:\ProgramData\lynet\lynet.log`；Linux 日志：`journalctl -u lynet -n 200 --no-pager`。服务端：`lynet-server logs 200`。

---

## 10. 安全与隐私

- **端到端加密**：X25519 静态密钥对 → HKDF-SHA256 会话密钥 → AES-256-GCM 报文认证。服务端中继不解密。
- **网络密钥**：`secret` 是加入网络的凭证。公共心跳服务器开放了 `open_join`，知道地址的人都能领取密钥——同一服务器上的节点彼此可见。有敏感服务时请用系统防火墙限制来源。
- **管理页**：默认只监听 `127.0.0.1:19999`。对外开放必须设强密码，并建议配合反向代理 + HTTPS。
- **防火墙**：仅放行必要的 ICMP 与 UDP 7789；不要把 `lynet` 网卡归类为「公用网络」。
- **生产环境**：建议自建服务端，而非依赖公共心跳服务器。

---

## 11. 附录

### 11.1 默认端口

| 端口 | 用途 |
| --- | --- |
| TCP 7788 | 节点注册 / 心跳 / API |
| UDP 7788 | 打洞信令 / 服务器中继 |
| UDP 7789 | 节点间数据面 |
| TCP 19999 | Web 管理页（自建服务端） |

### 11.2 文件路径

| 项 | Windows | Linux |
| --- | --- | --- |
| 客户端配置 | `C:\ProgramData\lynet\lynet.json` | `/etc/lynet/lynet.json` |
| 身份密钥 | `C:\ProgramData\lynet\identity.json` | `/etc/lynet/identity.json` |
| 状态文件 | `C:\ProgramData\lynet\status.json` | `/var/lib/lynet/status.json` |
| 日志 | `C:\ProgramData\lynet\lynet.log` | `journalctl -u lynet` |
| 服务端配置 | — | `/etc/lynet/server.json` |
| 服务端状态 | — | `/var/lib/lynet/state.json` |

### 11.3 目录结构

```
github_release/
├── README.md / README_EN.md / README_RU.md / README_JA.md / README_FR.md
├── MANUAL.md / MANUAL_EN.md / MANUAL_RU.md / MANUAL_JA.md / MANUAL_FR.md   # 本手册
├── COMPARISON.md / COMPARISON_EN.md / COMPARISON_RU.md                      # 同类软件对比
├── server/linux/              # 自建服务端
├── client/linux/              # Linux 客户端
├── client/windows-go-headless/# Windows Go 无界面客户端
├── installers/                # 一键安装包
└── source/                    # 完整源码（已脱敏）
```

### 11.4 相关链接

- 项目主页：https://github.com/yztcsn/lynet
- 最新版本：https://github.com/yztcsn/lynet/releases/tag/v1.0.34
- 同类软件对比：[COMPARISON.md](COMPARISON.md)

---

**lynet 详细使用手册** · v1.0.34 · 项目：yztcsn
