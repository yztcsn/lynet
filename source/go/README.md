# lynet —— 自建异地虚拟局域网（类 ZeroTier）

Go 语言实现，单一二进制，零第三方依赖。

**纯 P2P 架构**：公网服务器只做「节点注册 + 地址交换 + 打洞信令」，**不转发任何数据**。
客户端之间通过 NAT 打洞建立 UDP 直连，数据走 X25519 + AES-256-GCM 端到端加密。
服务端即使被入侵也看不到、也转不了你的流量。

## 一、已部署的服务端

| 项目 | 值 |
| --- | --- |
| 服务器 | YOUR_SERVER_IP |
| 节点端口 | 7788（TCP 注册/心跳 + UDP 打洞信令，同端口） |
| Web 管理 | http://YOUR_SERVER_IP:19999 （首次打开时创建管理员账号密码） |
| 网络密钥 | `YOUR_NETWORK_SECRET` |
| 虚拟网段 | 10.88.0.0/16（节点加入时随机分配 IP，永久租约绑定节点 ID） |
| 服务 | `systemctl status lynet-server`（已 enable，开机自启） |
| 数据 | `/etc/lynet/server.json`、`/var/lib/lynet/state.json`、`/var/lib/lynet/admin.json` |

### 服务端管理命令

服务器上不用记 systemctl，`lynet-server` 自带管理子命令：

```bash
lynet-server status      # 服务状态 + 节点总数/在线数 + 节点表
lynet-server nodes       # 只看节点表
lynet-server restart     # 重启（start / stop 同理）
lynet-server logs 100    # 最近 100 行日志
lynet-server version
```

> 服务器上没有装客户端时，直接敲 `lynet` 会提示「本机运行的是 lynet 服务端」，并列出上面的命令，不会再去读 `/etc/lynet/lynet.json`。

## 二、Web 管理界面（19999）

首次访问 `http://YOUR_SERVER_IP:19999` 会要求创建管理员账号（用户名 + 密码，密码用 PBKDF2-HMAC-SHA256 加盐存储），
创建后凭账号密码登录（HMAC 签名 Cookie，24 小时有效）。

登录后可对每个客户端节点：

- **重命名**：给节点起业务名（如「办公室NAS」），客户端上报的自定义名不会覆盖；
- **重新分配 IP**：改成任意网段内地址，客户端 10 秒内热更新 TUN 地址，无需重启；
- **禁用 / 启用**：被禁用的节点无法注册与同步（等于踢下线）；
- **删除**：从网络中移除节点，其 IP 释放给后续节点。

> 管理端只能看到节点元数据（名称、虚拟 IP、平台、最后在线时间、观测到的公网地址），
> 没有任何流量转发能力——这是设计上的硬约束。

## 三、安装客户端

### Linux（TUN 模式，直接获得虚拟 IP，可 ping / ssh / 访问任意端口）

```bash
bash install.sh client -s YOUR_SERVER_IP      # 只需要服务器地址，密钥/节点名/端口全自动
```

安装脚本会自动：向服务端领取网络密钥（`GET /api/join`）、节点名取主机名、端口默认 7788、模式 tun。
想手工指定时仍可加 `-k <密钥> -n <名称> -p <端口>`。

- 自动注册 systemd 服务并 **开机自启**；
- `ip addr show lynet0` 可看到 10.88.x.y，同网段节点之间直接 `ping 10.88.0.3`；
- `lynet ip` 只输出本机虚拟 IP，便于脚本取用。

### Windows 无界面版（lynet-headless，推荐用于批量部署）

解压 `lynet-windows-headless-amd64.zip`，右键 `install.bat` → 以管理员身份运行，**没有任何交互**：

- 服务端地址与网络密钥已内置（YOUR_SERVER_IP:7788 / 当前网络密钥），双击即装好并入网；
- **无窗口、无托盘、无任何界面**：以 SYSTEM 计划任务在**开机时**自启（session 0），装完即静默常驻；
- 节点名称**自动取计算机名**（如 `DELL`、`HASEE`），不需要也不允许手工指定；
- 安装后自动创建 `lynet` 虚拟网卡并分配 `10.88.x.y/16`，可直接 `ping/ssh/浏览器` 访问其它节点。

```powershell
lynet status | peers | ip | restart     # 仍可在任意命令行查看/管理
winget/命令行静默重装：install.ps1 -Server <ip:port> -Secret <key>
```

卸载：`uninstall.bat`（同样静默）。

### Windows 托盘版（可选）

需要托盘图标时用 `lynet-windows-amd64.zip`：登录后自启、托盘右键可看状态/退出，节点名同样取计算机名。

### Windows（wintun TUN，同样获得真正的虚拟网卡）

右键 `install.bat` → 以管理员身份运行，按提示输入服务器地址与网络密钥。

- 安装后创建名为 **lynet** 的 wintun 虚拟网卡（`ipconfig` 可见），自动分配 `10.88.x.y/16`；
  之后**直接** `ping 10.88.0.3`、`ssh root@10.88.0.3`、浏览器打开 `http://10.88.0.3:8080`，
  与局域网一模一样，不再需要代理或端口映射；
- 启动后 **常驻托盘**（右键图标：查看运行状态 / 退出 lynet），开机登录后自动以隐藏窗口启动，不弹控制台；
- 界面为 **CLI**：所有操作在命令行完成（见下表）；
- 创建网卡需要管理员权限，因此自启项是「登录时以最高权限运行」的计划任务；卸载会一并清理。

> 代理模式仍保留：`install.bat` 加 `-ProxyMode`，或把 `lynet.json` 的 `mode` 改成 `proxy`，
> 则在 `127.0.0.1:11080` 提供 SOCKS5，配合 `forwards` 端口映射使用（适合无法创建网卡的环境）。

## 四、命令

```bash
lynet start      # 启动（Linux: systemctl start；Windows: 后台拉起并显示托盘）
lynet stop       # 停止
lynet restart    # 重启
lynet status     # 本节点信息（虚拟 IP、服务端连通、在线对端数）
lynet peers      # 对端列表（虚拟 IP / 平台 / 是否直连 / RTT / 对端地址）
lynet ip         # 只输出本机虚拟 IP
lynet            # 不带参数：进入 CLI 交互界面（status/peers/ip/stop/restart/help/exit）
```

Windows 安装时已把 `C:\Program Files\lynet` 加入系统 PATH，可在任意命令行窗口直接敲 `lynet`。

## 五、工作原理

1. **注册**：客户端用网络密钥 `POST /api/register`，服务端分配虚拟 IP 与令牌；身份是 X25519 静态密钥对（`identity.json`）。
2. **心跳**：每 10 秒 `POST /api/sync` 拿对端列表与候选地址；每 15 秒向服务端 UDP 发一次注册包，服务端据此记录本节点的公网 `IP:端口`（NAT 映射）。
3. **打洞**：双方拿到候选地址（公网观测地址 + 客户端本地网卡地址）后，同时向对端发送加密 punch 包，
   任一方收到可解密报文即判定直连成功；之后每 3 秒保活，直连失效自动重打洞。
   候选地址全打不通时自动升级为**激进模式**：对公网候选做端口预测（观测端口 ±8）与随机端口扫描，
   双方同时扫描构成生日悖论，用来穿透对称型 NAT；对端从未知源端口打进来时，PONG 会回到该源地址
   （peer-reflexive），命中的新路径能被立刻确认。
4. **不中转**：直连不上就一直重试（`lynet peers` 显示「否」）。**服务端没有任何转发代码路径**，
   数据面只存在于客户端之间。
5. **数据面**：Linux 用内核 TUN（MTU 1280）收发原始 IP 包；Windows 用自研可靠流复用层承载 SOCKS5 / 端口映射。
6. **加密**：会话密钥 = X25519(本端私钥, 对端公钥) → HKDF-SHA256；报文 AES-256-GCM，头部仅含 magic/版本/类型/收发节点 ID/nonce。

## 六、卸载

```bash
bash uninstall.sh          # Linux：停服务、禁用自启、删命令、删配置
bash uninstall.sh -k       # 保留配置
```

Windows：右键 `uninstall.bat` → 以管理员身份运行（`-KeepConfig` 保留配置），会同时清理自启项、防火墙规则、PATH、计划任务残留。

## 七、目录结构

```
lynet/
├── cmd/lynet/          客户端 CLI（REPL + start/stop/restart/status/peers/ip/run/init）
├── cmd/lynet-server/   协调服务器 + Web 管理（admin.go）
├── internal/proto/     报文格式 + AES-256-GCM 会话
├── internal/stream/    基于 UDP 的可靠流复用（SOCKS5/端口转发用）
├── internal/node/      节点核心：同步、打洞、TUN、IP 热更新、状态
├── internal/proxy/     SOCKS5 与端口映射
├── internal/tun/       TUN 设备（Linux 内核 TUN / Windows wintun）
├── internal/ctl/       本地控制接口 127.0.0.1:11079（CLI ↔ 常驻进程）
├── internal/tray/      Windows 托盘（纯 syscall，无第三方库）
├── internal/app/       进程组装
├── deploy/             install.sh / uninstall.sh / windows/*
├── build.ps1           一键构建全平台发布包到 dist/
└── dist/               发布包（zip）
```

## 八、排障

```bash
lynet status                 # 服务端连通性 + 在线对端
lynet peers                  # 「直连」列是否为「是」
journalctl -u lynet -n 50    # Linux 客户端日志
journalctl -u lynet-server -n 50
```

- 服务器需放行 **7788 TCP + UDP** 与 **19999 TCP**（安装脚本会尝试自动加 iptables 规则，云厂商安全组需自行放行）。
- 服务端默认允许「免密钥加入」：任何人知道地址就能 `GET /api/join` 领取密钥并入网（方便客户端只填 IP）。不想开放时在 `/etc/lynet/server.json` 加 `"open_join": false` 并重启，之后客户端必须用 `-k` 手动给密钥。
- Linux 客户端需 `/dev/net/tun`（安装脚本会尝试 `modprobe tun`），10.88.0.0/16 不能与现有网络冲突。
- **与 ZeroTier / 其它 VPN 共存**：lynet 用自己独立的 wintun（Windows）/tun（Linux）网卡，不复用任何第三方隧道，可与 ZeroTier、Tailscale 同时运行。唯一冲突风险是**网段重叠**——ZeroTier 默认池是 `10.147.17.0/24`，所以 lynet 曾用的 `10.147.0.0/16` 会与它打架，现已迁移到 `10.88.0.0/16`。若你的 ZeroTier 自定义网段也落在 `10.88.x`，务必在 `/etc/lynet/server.json` 把 `cidr` 改成别的（如 `10.99.0.0/16`）并重启；客户端会在日志里打印「网段与某网卡地址重叠」的中文告警。
- 同一公网 IP 下的两台机器（同 NAT）优先走局域网地址直连；若路由器不支持 NAT 回流，公网地址互相打洞会失败，此时靠 LAN 地址即可。
- Windows 网卡名叫 `lynet`（wintun），若被杀软拦截驱动加载，日志会出现「加载 wintun.dll 失败」；把 `wintun.dll` 与 `lynet.exe` 放同目录即可。
- Windows 客户端必须管理员权限运行（创建网卡用），`lynet start` 由安装的计划任务拉起时已带最高权限。
- 双方都是对称型 NAT（如部分 4G/5G、企业出口）时，原本几乎必然打不通；v1.0.2 起会持续做端口预测 + 随机端口扫描（双方同时扫描），成功率大幅提升，但不能保证 100%——极严格的 CGNAT 组合属于纯 P2P 的物理极限，本方案不提供中继。

## 九、性能与传输优化

- 客户端 UDP 读写缓冲已调为 16 MiB，Windows wintun 环形缓冲 16 MiB，收包缓冲 256 KiB；Linux 安装脚本会写入 `/etc/sysctl.d/99-lynet.conf` 提高系统 UDP 缓冲上限。老机器手工升级后可执行 `sysctl -q -p /etc/sysctl.d/99-lynet.conf`（文件不存在时可重新运行安装脚本）。
- MTU 默认 `1400`，两端应保持一致。如果底层是 ZeroTier（虚拟网卡 MTU 2800），可把两端 `mtu` 提到 `2700`，减少一半包数；底层只有 1500 以太网时不要超过 1420，否则公网分片会适得其反。
- `lynet.json` 的 `fast_mode` 默认 `true`：数据载荷不加密，只对 20 字节报文头和 16 字节认证标签做 AES-GCM 校验，可防止伪造包注入，同时省掉每个包对整段载荷的加密开销。该能力通过保活包里的 `fast=1` 标记协商，只有双方都支持才启用，因此与旧版节点混跑时自动退回全加密，不会互不通信。对安全性要求高的场景可设为 `false` 恢复全程加密。
- 数据面采用双协程收包、单 UDP socket、网段/本机地址缓存、明文零加密开销；统计日志每分钟输出一次，可用 `lynet peers` 查看传输 RTT。ICMP 在 Windows 大流量下的时延还受 wintun 与系统 TCP/IP 栈交接影响，不等同于隧道 UDP RTT。实测单条 TCP 流约 15–17 MB/s，多条流并行可叠加到 23 MB/s 以上，此时两端 lynet 的 CPU 均不到 15%。
- `raw_mode`（默认 `true`）在双方保活里协商 `raw=1`，双方都支持时数据面改用 24 字节明文头（20 字节路由头 + 4 字节序号），彻底不做 AES 加密、认证和每包随机数；与旧节点混跑时自动退回 `fast_mode`/全加密。写 `false` 可恢复加密。
- 永不中继：服务端只做注册/心跳/地址交换，数据面不存在任何服务端转发路径；打洞失败就是不通。
- 打洞使用单一 UDP 端口；有节点未直连时 1 秒一轮向所有候选发包，全部直连后降到 6 秒以节省 CPU；对方从新源端口回连会自动加入候选。
- **激进打洞（对称 NAT 兜底，默认开启）**：双向静默超过 8 秒后，每轮额外向对端公网地址发 96 个探测包——先把观测端口 ±1…±8 打一遍（家用/企业 NAT 常按 +1 递增分配外部端口），其余在 1024–65535 随机取样；单次窗口 40 秒、随后冷却 25 秒，带宽约 96 包/秒/对端。对端收到后 PONG 回到**包的来源地址**，命中的新路径立刻转正。写 `"aggressive_punch": false` 可关闭。
- **私网候选无回包自动降级**：每个候选地址都记录「最近一次探测 / 最近一次回包」。私网候选连续 6 秒只有出包、没有 PONG 或真实数据，就把它的评分降到 0（低于任何公网地址），30 秒冷却后重新给机会。多个站点都用 `192.168.1.0/24` 时，对端私网地址在本机看来「同网段」却只在对端本地可达，该候选会长期霸占最高优先级，症状正是「有出包、零回包、直连一直显示否」；降级后公网地址得以接管。
- `lan_networks`：额外声明"同局域网"的网段，例如 `["192.168.1.0/24"]`。网卡自动发现会把 ZeroTier 的 172.16.x 也当成同网段，从而冷落真正走网关的另一内网；显式声明的网段优先级最高，并会主动探测更优候选，收到回包后自动切换。
- `blocked_ports`（默认 `[9993]`）会丢弃 TUN 入口/出口中源或目的端口命中的 TCP/UDP 报文，防止底层也跑 ZeroTier 时两个 overlay 互相承载形成流量环路（表现为下载起步几百 KB、取消后机器十几秒到一分钟不可达）。显式写 `[]` 可关闭。
- Linux 客户端打开 TUN 时会自动给虚拟网段设置 `initcwnd=256/initrwnd=256`，解决高 RTT 隧道里 TCP 起步十几秒只有几百 KB/s 的问题。
- 直连保活同时参考收发方向的活动时间，单向上传不会再每 12 秒被误判为"直连断开"并重新打洞；同优先级候选地址切换阈值提高到 10 秒，避免双网卡/双层 VPN 场景来回抖动。
- 若底层是 ZeroTier，建议同时在 ZeroTier 的 `local.conf` 中禁止它使用 lynet 网卡：
  ```json
  { "settings": { "interfacePrefixBlacklist": ["lynet"] },
    "physical": { "10.88.0.0/16": { "blacklist": true } } }
  ```
  修改后重启 zerotier-one 生效；重启期间远程 SSH 会短暂中断。

