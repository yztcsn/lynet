# lynet 虚拟局域网组 异地组网

> 支持自行部署服务端（也可用作者心跳服务器即装即用）、默认无需中继（可在管理页手动指定节点中继）、无需配置端口映射 —— 装好客户端就能像在同一个机房一样互相 `ping` / `ssh` / 访问任意端口。
>
> English: [README_EN.md](README_EN.md) · Русский: [README_RU.md](README_RU.md) · 日本語: [README_JA.md](README_JA.md) · Français: [README_FR.md](README_FR.md)

| 同类软件对比 | 中文 | English | Русский |
| --- | --- | --- | --- |
| Tailscale / ZeroTier / WireGuard / EasyTier | [查看](COMPARISON.md) | [View](COMPARISON_EN.md) | [Смотреть](COMPARISON_RU.md) |

> ## 🆕 最新版本 v1.0.24：进程守护，意外退出自动拉起
>
> - **Windows 进程守护**：一键安装脚本注册的任务改为「开机启动 + 每 5 分钟重复」双触发器，配合 `IgnoreNew`。客户端进程被强杀、崩溃或异常退出后最多 5 分钟自动恢复；进程仍在运行则不会重复启动。卸载脚本仍清理同一个任务。
> - **Linux 服务守护**：systemd 单元保持 `Restart=always`，进程退出后由系统立即拉起。
> - **前序版本**：心跳服务器迁移与发现页回退、管理页客户端版本列、手动节点中继与自动反向路由、管理页自动刷新保护、ICE 式 prflx 端点回传、端口预测 ±64、定向双向打洞、令牌持久化 + 公钥认领、IPv6 辅助直连。
>
> 下载：`client/`（Windows C++ / Go-headless、Linux）、`installers/`（一键包）、`lynet-android-v1.0.24.apk`（已签名）。详见 [Release 说明](https://github.com/yztcsn/lynet/releases/tag/v1.0.24)。

lynet 是一个**纯 P2P 的异地虚拟局域网**工具。它用 TUN 虚拟网卡把分散在各处的机器放进同一个网段（`10.88.0.0/16`），节点之间直接建立 UDP 直连，流量**不经过任何服务器中转**。

公网服务器在这里只扮演「心跳服务器 / 协调服务器」的角色：负责节点注册、虚拟 IP 分配、地址交换、NAT 打洞信令和中继配置下发。它**没有数据转发的代码路径**，即使服务器被攻破，攻击者也看不到、更转发不了你的任何流量。打洞失败时默认就是不通；如需打通，只能由管理员在管理页**手动指定一台节点为另一台做中继**，数据只走节点之间，不存在「自动降级到服务端中继」。

## 核心特性

- **纯 P2P，服务端零中转**：服务端只做注册 / 心跳 / 地址交换 / 打洞信令 / 中继配置下发，数据面只存在于客户端之间。
- **可选手动中继**：管理页可为指定节点选择中继节点；仅在该节点无法直连目标时启用，数据由中继节点转发，服务端不碰流量。
- **真正的虚拟网卡**：Windows 用 Wintun、Linux 用内核 TUN，装完直接 `ping 10.88.x.y`、`ssh`、浏览器访问，不需要 SOCKS5 代理或端口映射。
- **支持自行部署服务端**：可以直接用作者提供的公共心跳服务器（只需填一个服务器地址，密钥自动领取），也可以按第三节自行部署私有服务端。
- **端到端加密**：X25519 静态密钥对 + HKDF-SHA256 会话密钥 + AES-256-GCM 报文认证；可选全加密模式。
- **自动 NAT 打洞**：同一 NAT 下优先走内网地址，公网地址做回连，双向保活、失效自动重打洞。
- **Web 管理界面**（自建服务端时）：重命名节点、改虚拟 IP、禁用/删除节点，只看元数据、无流量能力。
- **多平台**：Linux（amd64 / arm64）、Windows（C++ 版 / Go 无界面版）。
- **单文件部署**：服务端和客户端都是单一二进制，无第三方运行时依赖。
- **进程守护**：Windows 一键包注册开机自启 + 每 5 分钟守护任务，进程意外退出后会自动拉起；Linux 由 systemd 的 `Restart=always` 守护。

---

## 一、快速开始：支持自行部署服务端

**默认使用作者心跳服务器，即装即用。** 你不需要买服务器、不需要备案、不需要开放任何入站端口。作者的公共心跳服务器只负责帮你和队友**互相找到对方**（路由获取 / 地址交换），真正的数据走你们的机器之间直连。需要完全私有的网络时，可按第三节自行部署服务端。

### 1. 加入网络

在每一台需要组网的机器上安装客户端（Windows 与 Linux 的安装方式都在本节）：

1. 下载本仓库 `client/windows-go-headless/`（无界面版）、`client/windows-cpp/`（C++ 版）或 `client/linux/`（Linux）整个目录；
2. 右键 `install.bat` → **以管理员身份运行**；
3. 脚本内置服务器地址 `YOUR_SERVER_IP:7788`，会自动向服务端领取网络密钥、生成节点配置、创建名为 `lynet` 的虚拟网卡并分配 `10.88.x.y`，然后注册开机自启。

> 想换服务器？只需改 `install.bat` 顶部这一行：
> ```bat
> set "SERVER=YOUR_SERVER_IP:7788"
> ```

### 2. 验证

```powershell
lynet ip        # 本机虚拟 IP，例如 10.88.0.5
lynet peers     # 对端列表：虚拟 IP / 平台 / 是否直连 / RTT
ping 10.88.0.6  # 队友的虚拟 IP
```

`peers` 里「直连」列显示「是」就说明 P2P 隧道已建立。此后 `ssh root@10.88.0.6`、浏览器打开 `http://10.88.0.6:8080` 都和在局域网里一样。

### 3. 关于公共心跳服务器的说明

- 默认网段 `10.88.0.0/16`，节点加入时**随机分配**一个虚拟 IP，按 `10.88.0.x` → `10.88.1.x` 成段填充（段内随机），地址聚集便于排查；租约**不再永久**：节点删除立即释放，离线超过 7 天自动回收（`lease_ttl_hours` 可调）；重连期间仍保留原 IP；需换 IP 可在 Web 管理端「释放IP」或「改IP」；
- 服务端开放了 `open_join`，任何人知道地址都能 `GET /api/join` 领取密钥——**这意味着同一个心跳服务器上的节点彼此可见、可互相访问**。如果你的机器上有敏感服务，请自行用系统防火墙限制来源；
- 服务端能看到节点的名称、虚拟 IP、公网出口地址等元数据，但**看不到也不传输你的任何业务流量**；
- 如果你需要完全私有的网络（自己的网段、自己的密钥、自己的管理后台），请用第三节自建服务端。

---

## 二、客户端安装（Windows / Linux）

### Windows 客户端

本仓库提供两个预配置版本，**都只需改 `install.bat` 里的 SERVER 一行，双击即装**：

| 目录 | 版本 | 自启方式 | 界面 |
| --- | --- | --- | --- |
| `client/windows-go-headless/` | Go 语言、无界面（推荐批量部署） | SYSTEM 计划任务，开机自启（session 0） | 无窗口、无托盘 |
| `client/windows-cpp/` | C++ 版、更低 CPU 占用 | SYSTEM 计划任务，开机自启 | 无托盘 |

两个版本都会：
- 自动从 `http://<SERVER>/api/join` 领取网络密钥（服务端关闭 `open_join` 时可在 `install.ps1` 用 `-Secret` 指定）；
- 节点名取计算机名，创建 `lynet` 虚拟网卡（Wintun，MTU 1400）；
- 放行程序 / UDP 7789 / ICMP 入站，并把网卡归类为专用网络；
- 注册 SYSTEM 计划任务，崩溃自动重启。

**安装**：右键 `install.bat` → 以管理员身份运行。
**卸载**：右键 `uninstall.bat` → 以管理员身份运行。默认保留 `C:\ProgramData\lynet` 的配置与节点身份（重装后身份不变）；要彻底清理，运行：

```powershell
powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig
```

**常用命令**（安装时已把程序目录加入系统 PATH）：

```powershell
lynet status     # 本机虚拟 IP、服务端连通性、在线节点数
lynet peers      # 对端列表与直连状态
lynet ip         # 只输出虚拟 IP
lynet restart    # 重启客户端
```

> 注意：Wintun 虚拟网卡 `lynet` 卸载脚本不会自动删除（避免误删另一套客户端的网卡），需要时请在设备管理器中移除。

### Linux 客户端

`client/linux/` 内含 amd64 / arm64 预编译二进制，使用内核 TUN，注册 systemd 服务开机自启：

```bash
cd client/linux
sudo bash install.sh client -s YOUR_SERVER_IP:7788   # 默认作者心跳服务器，密钥自动领取
# 自建服务端且关闭 open_join 时：
sudo bash install.sh client -s <你的服务器IP> -k <密钥>
```

脚本会创建内核 TUN 网卡 `lynet`、分配 `10.88.x.y`、安装 `lynet` systemd 服务并优化 UDP 缓冲区。安装后可用 `lynet status` / `lynet peers` / `lynet ip` 查看状态，卸载运行 `sudo bash uninstall.sh`。

> `-s` 后面换成你自建服务端的 `公网IP:7788` 即可切到私有网络。

---

## 三、自建服务端（可选）

想要完全私有的网络时，在一台有公网 IP 的 Linux 服务器上安装协调服务端：

```bash
# amd64 / arm64 二进制都在 server/linux/ 目录
cd server/linux
sudo bash install.sh server
```

安装脚本会：
- 生成随机网络密钥（或用 `-k <密钥>` 指定），写入 `/etc/lynet/server.json`；
- 注册 `lynet-server` systemd 服务（开机自启、崩溃重启）；
- 优化 UDP 缓冲区 `/etc/sysctl.d/99-lynet.conf`；
- 放行 **7788 TCP + UDP**（节点注册/心跳/打洞信令）和 **19999 TCP**（Web 管理）；
- 虚拟网段默认 `10.88.0.0/16`。

安装结束会打印网络密钥和 `Web 管理地址 http://<公网IP>:19999`。**首次打开时创建管理员账号密码**。

### 服务端管理

```bash
lynet-server status      # 状态 + 在线节点
lynet-server nodes       # 节点表
lynet-server restart     # 重启
lynet-server logs 100    # 最近 100 行日志
lynet-server version
```

Web 管理后台可以重命名节点、改虚拟 IP、禁用/删除节点，并在节点表中勾选后**多选批量释放** IP（客户端 10 秒内热更新）。IP 按 /24 成段随机分配；租约不再永久，删除节点即释放地址，节点离线超过 7 天后自动连节点带租约一起清理。管理端**只能看到节点元数据，没有任何流量转发能力**。

### 手动指定客户端中继

在节点表的「中继」列中，为目标节点选择一个中继节点（或保持「直连」）。适用场景：A 能直连 B、B 能直连 C，但 A 无法直连 C——把 C 的中继设为 B 后，A→C 的流量会经 B 转发，回程也会自动学习走 B。配置约 10 秒后随下一次心跳下发到客户端。

注意：承担中继的节点和源节点都必须升级到 **v1.0.18 或更高**；旧客户端不认识中继报文。中继节点需要同时能直连源节点和目标节点。服务端只下发中继配置，不转发任何业务流量。

### 让客户端连你的服务器

Windows 客户端把 `install.bat` 的 `SERVER` 改成你自己的 `公网IP:7788`。如果自建时关闭了 `open_join`（在 `/etc/lynet/server.json` 加 `"open_join": false`），还需要在 `install.ps1` 里给 `-Secret <你的密钥>`。

Linux 客户端（在 `client/linux/` 目录）：

```bash
cd client/linux
sudo bash install.sh client -s <你的服务器IP>        # 只需服务器地址，密钥自动领取
sudo bash install.sh client -s <IP> -k <密钥>        # open_join 关闭时手动指定
```

---

## 四、工作原理

1. **注册**：客户端用网络密钥向服务端注册，服务端分配虚拟 IP；身份是 X25519 静态密钥对（`identity.json`）。
2. **心跳**：客户端定时同步节点列表和候选地址；服务端记录各节点的公网 `IP:端口`（NAT 映射）。
3. **打洞**：双方拿到候选地址后同时向对方发加密 punch 包，收到可解密报文即判定直连成功；之后定期保活。
4. **不中转**：直连不上就一直重试（`lynet peers` 显示「否」）。服务端没有任何数据转发路径。
5. **数据面**：Linux 内核 TUN / Windows Wintun 收发原始 IP 包；报文头含 magic / 版本 / 类型 / 收发节点 ID / nonce。
6. **加密**：会话密钥 = X25519(本端私钥, 对端公钥) → HKDF-SHA256；默认全量 AES-256-GCM，可用 `raw_mode` / `fast_mode` 换取更低 CPU 占用（见第七节）。

## 五、默认配置与性能

| 项 | 默认值 | 说明 |
| --- | --- | --- |
| 网段 | `10.88.0.0/16` | 不要与现有网络网段重叠 |
| MTU | `1400` | 两端一致；底层是 1500 以太网时不要超过 1420 |
| 节点端口 | `7788` | TCP 注册/心跳 + UDP 打洞信令，同端口 |
| 客户端监听 | `7789` | UDP |
| Web 管理 | `19999` | 仅自建服务端有 |
| UDP 缓冲 | 16 MiB | 安装脚本已写入 sysctl 调优 |
| `raw_mode` | `true` | 双方协商后使用明文头，CPU 最低；`false` 恢复全程加密 |
| `fast_mode` | `true` | 载荷不加密、仅头部认证；与旧节点混跑自动回退 |
| `blocked_ports` | `[9993]` | 防止与其他组网工具形成流量环路 |

> 若现有网络也用了 `10.88.x`，请在服务端 `server.json` 把 `cidr` 改成别的网段（如 `10.99.0.0/16`）并重启。

## 六、常见问题

**Q：没有公网 IP / 在 NAT 后面，能用吗？**
能。这就是设计目标。客户端主动连心跳服务器，然后通过打洞直连对端，不需要你开放任何入站端口。

**Q：服务端会不会看到我的流量 / 能不能当跳板？**
不会。服务端代码里没有数据转发路径，只处理注册、心跳和地址交换。打洞失败就是不通。

**Q：`lynet peers` 一直显示「否」？**
双方都是对称型 NAT（部分 4G/5G、企业出口）时无法打洞，这是纯 P2P 的固有限制。同 NAT 下可检查路由器是否支持 NAT 回流（hairpin）。

**Q：装完有 IP 但 ping 不通对端？**
检查系统防火墙是否放行 ICMP 与 `lynet` 网卡；Windows 安装脚本会自动放行，全新系统若被划为「公用网络」需手动改为「专用」。

**Q：和 ZeroTier / Tailscale 冲突吗？**
不冲突，lynet 用自己独立的虚拟网卡。唯一风险是网段重叠，按第五节改 `cidr` 即可。

**Q：心跳服务器挂了会怎样？**
已建立的直连不受影响（数据不经过服务器）；服务端恢复后节点会自动重新注册。

## 七、目录结构

```
github_release/
├── README.md / README_EN.md / README_RU.md / README_JA.md / README_FR.md
├── COMPARISON.md / COMPARISON_EN.md / COMPARISON_RU.md   # 同类软件对比
├── source/                         # 完整源码（C++ / Go，已去除公网服务器 IP）
├── server/linux/                   # 自建服务端（可选）
│   ├── lynet-server-linux-amd64
│   ├── lynet-server-linux-arm64
│   ├── install.sh
│   └── uninstall.sh
└── client/
    ├── linux/                      # Linux 客户端（amd64 / arm64 + 安装脚本）
    ├── windows-cpp/                # C++ 客户端（预配置 SERVER）
    └── windows-go-headless/        # Go 无界面客户端（预配置 SERVER）
```

## 八、许可与免责声明

本项目按「现状」提供，不附带任何明示或担保。使用者应自行评估在自身网络环境中的适用性，并遵守所在地法律法规。作者提供的公共心跳服务器为便利用途，不保证可用性、稳定性或安全性；生产环境建议自建服务端。

---

**项目名**：lynet 虚拟局域网组 异地组网 · **GitHub**：yztcsn
