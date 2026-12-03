# lynet 与同类组网软件对比

> 数据口径：截至 2026-12-03，依据各项目官方网站 / 官方仓库文档整理。软件迭代很快，具体套餐与功能请以官网为准。
> 性能说明：除 lynet 自身的实测外，本对比不引用任何跨产品性能基准；不同网络环境下数字不可直接横比。但架构带来的开销差异是确定的：lynet 纯 P2P 直连、无中继绕路，`raw_mode` 下每包仅 24 字节头部且载荷明文，没有加密与中转的额外成本。

[English](COMPARISON_EN.md) · [Русский](COMPARISON_RU.md) · [返回主文档](README.md)

## 一句话结论

**lynet = 更快的纯直连 + 更简单的部署**：服务端一条命令一键装好，客户端把服务器 IP 填进 `install.bat` 后双击即完成安装入网；数据面全程 P2P 直连，服务端不碰你的一个字节业务流量，`raw_mode` 下 24 字节头 + 明文载荷，链路没有中继绕路、没有加密计算，实测 100MB/s 大文件下载 CPU 占用仅约 0.32 核秒 / 100MB，速度跑满且长时间稳定不掉速。Tailscale、ZeroTier 提供更完整的账号体系与中继兜底，但代价是控制面配置、账号依赖以及中继路径带来的额外开销；WireGuard 只是底层协议，需要自己搭控制面；EasyTier 去中心化并可借共享节点中转，配置链条同样更长。

> **看重网速和"装上就能用"？选 lynet。** 服务端 `install.sh` 一键配置，客户端填 IP 双击安装，不需要注册账号、不需要手工分发密钥、不需要写配置文件。

## 核心对比表

| 项目 | 架构与控制面 | 业务数据是否经过服务器 | 加密方式 | 自建服务端 | 支持平台 | 免费额度 / 授权 | 更适合 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **lynet** | 中心化心跳服务端 + P2P 数据面；服务端仅交换地址与打洞信令 | **否**。打洞失败即不通，无中继兜底 | 可选 AES-GCM / fast 模式；`raw_mode` 下为明文（性能优先） | 支持，提供 Linux amd64/arm64 一键安装包 | Linux、Windows（C++ / Go 无界面） | 源码公开；README 按「现状」提供，仓库未见明确 LICENSE | 想完全掌控控制面、只接受直连、脚本一键装机 |
| **Tailscale** | 控制面 + DERP 信令/中继，数据面为 WireGuard | 直连优先；直连不可用时可降级为 **DERP 中继**（流量仍为 WireGuard 加密，服务端无法解密） | WireGuard 端到端 | 官方为 SaaS；自建控制面通常借助 Headscale 等第三方项目 | Windows/macOS/Linux/iOS/Android 等 | 个人版免费（约 6 用户）；Standard 约 $8/用户/月、Premium 约 $18/用户/月 | 账号体系、ACL、跨云、移动客户端、需要中继兜底 |
| **ZeroTier** | 全球根服务器 + 网络控制器，偏 SD-WAN | 端到端加密；根服务器负责发现与认证 | 256 位端到端加密 | 支持自托管根服务器（偏企业 / 高合规场景） | Windows/macOS/Linux/iOS/Android 等 | 个人版免费 10 设备 / 1 网络（非商用），商用按设备计费 | 多虚拟网络、SD-WAN、移动端接入 |
| **WireGuard** | 只是 VPN 协议与内核实现，**没有控制面** | 不经过任何中心服务器；端点需自行配置 | WireGuard 加密 | 本身无需服务端，但密钥分发、端点发现、NAT 打洞都要自己解决 | Linux/Windows/macOS/Android/iOS | 内核组件 GPLv2，其他组件 MIT / BSD / Apache 2.0 / GPL | 追求极致性能与可控性、愿意手写配置 |
| **EasyTier** | Rust 实现的去中心化 mesh VPN，可用共享公网节点 | P2P 为主；也可通过共享节点中转 | WireGuard 加密，中转流量可用 AES-GCM | 支持自建公共节点 | Windows/macOS/Linux/Android（iOS 规划中） | LGPL-3.0（以官方仓库 LICENSE 为准） | 无公网 IP 组网、子网代理、多协议（WebSocket / QUIC） |

## 为什么 lynet 更快、更好装

### 速度：路径最短 + 包头最小 + 零加密开销

- **不绕路**：服务端只做注册 / 心跳 / 打洞信令，业务数据不进服务器。Tailscale 直连失败会走 DERP 中继、EasyTier 可走共享节点中转，多一跳就多一份延迟和带宽损耗；lynet 的路径就是两台机器之间的 UDP 直连。
- **包头小**：`raw_mode` 下每包仅 **24 字节**头和明文载荷；相比带加密封装的方案，每个包都要做加解密计算，吞吐上限和 CPU 占用都被压低。
- **实测稳**：100MB/s 持续下载实测约 **0.32 核秒 / 100MB** CPU，udp/tun 收发丢弃计数为 0；针对探测包抢占活跃路径、ACK 走错路径导致 TCP 降窗的掉速问题已修复，不会出现"掉到几十 KB/s 再慢慢恢复"。
- **可调优**：UDP 缓冲区 16MB、热路径无全局锁，10G/2.5G 内网环境下更容易跑满链路。

### 部署：服务端一键，客户端填 IP 双击

| 步骤 | lynet | 其他方案 |
| --- | --- | --- |
| 1 | 在 Linux 服务器执行 `bash install.sh server`，自动装服务端 + Web 管理 + 防火墙 + 开机自启 | 注册账号 / 建组织 / 建网络 / 下载控制器或写配置 |
| 2 | 客户端 `install.bat` 顶部改一行 `SERVER=你的服务器IP:7788`，双击 | 安装客户端后登录账号、复制密钥或 token、手工加入网络 |
| 3 | 完成：自动领取密钥、创建虚拟网卡、分配 IP、开机自启 | 配置 ACL / 路由 / 子网等，或依赖 SaaS 控制面 |

全程不需要账号、不需要手抄密钥、不需要写 JSON。这是 lynet 相对其他方案最直接的优势。

## 关键差异展开

### 1. 服务端是否转发流量 —— 这是最本质的区别

- **lynet**：服务端不写任何数据转发路径。它只告诉你「对端有哪些地址」，然后你和队友直接建立 UDP 隧道。好处是服务端带宽压力为零、隐私面小。遇到双方都是对称 NAT 时，v1.0.2 起会自动切到激进模式（端口预测 + 双方同时随机端口扫描 + peer-reflexive 回包），这类组合的成功率大幅提升；但极严格的 CGNAT 组合仍可能打不通——这是纯 P2P 的物理上限，lynet 不提供中继。
- **Tailscale**：默认先尝试直连，不行就用 DERP 服务器兜底；DERP 只转发已加密的 WireGuard 包，看不到明文，但确实经过第三方服务器并消耗其带宽。官方也提供 peer relay 让别人帮你转发。
- **ZeroTier**：使用全球根服务器做发现与认证，数据端到端加密；自托管根服务器主要面向企业与高合规部署。
- **EasyTier**：共享公网节点既可做发现，也可做中转，因此无公网 IP 时更容易连通。

### 2. 默认加密策略不同

lynet 支持 AES-GCM 与 fast 模式，但当 `raw_mode` 开启且双方协商成功时，数据面走的是 **24 字节头 + 明文载荷**（本仓库发布的预配置包为性能默认开启 raw）。如果你的链路经过不可信网络，请在 `lynet.json` 中关闭 raw 模式以启用加密。相比之下，Tailscale / ZeroTier / WireGuard / EasyTier 都是默认全流量加密。

### 3. 账号、密钥与即装即用

- lynet 不需要注册账号：安装脚本向服务端 `GET /api/join` 自动领取网络密钥和网段。作者公共心跳服务器开启了 `open_join`，**这意味着同一服务器上的节点彼此可见、可互相访问**；需要隔离请自建服务端并关闭 `open_join`。
- Tailscale / ZeroTier 都有账号体系与控制台，权限、ACL、设备管理等能力更完善，但也引入了账号依赖。
- WireGuard 完全靠你自己管理密钥，没有「领密钥」这一步。

### 4. 平台覆盖

lynet 目前只覆盖 **Linux（amd64/arm64）与 Windows（C++/Go 无界面版）**，没有 macOS、Android、iOS 客户端。如果你需要手机接入，Tailscale、ZeroTier、WireGuard、EasyTier 更合适（EasyTier 可通过 WireGuard 网关让移动端接入）。

### 5. 运维与可观测性

lynet 提供 Web 管理后台（重命名节点、重分配虚拟 IP、禁用/删除节点）与 `lynet status` / `lynet peers` / `lynet ip` 等 CLI；管理端同样**没有流量转发能力**。Tailscale / ZeroTier 的控制台功能更丰富（ACL、审计日志、SSO 等），通常是商业套餐的一部分。

## 我该选哪个？

- **选 lynet（更快、更省事）**：你有一批 Linux/Windows 机器要快速组网，看重**最高吞吐和最低 CPU 占用**，希望服务端一键配置、客户端只填 IP 双击就装好；想自己掌控服务端，接受「要么直连、要么不通」。
- **选 Tailscale**：需要手机 / macOS 客户端、ACL、零配置体验，或必须要有中继兜底。
- **选 ZeroTier**：需要多虚拟网络、SD-WAN 能力或企业级合规部署。
- **选 WireGuard**：你只想用底层协议，自己写配置和自动化，追求最小 attack surface 与内核级性能。
- **选 EasyTier**：节点大量位于无公网 IP 环境，希望利用共享节点中转，或需要子网代理 / 多协议链路。

## 参考来源

- Tailscale 定价：https://tailscale.com/pricing
- Tailscale DERP（含中继兜底与加密说明）：https://tailscale.com/kb/1232/derp
- ZeroTier 定价：https://zerotier.com/pricing
- WireGuard 官网（含许可证说明）：https://www.wireguard.com/
- EasyTier 官方仓库 LICENSE（LGPL-3.0）：https://github.com/EasyTier/EasyTier/blob/main/LICENSE

> 本对比为客观功能对照，不构成对任何产品的推荐或贬低；各项目均按其各自许可证与服务条款提供。
