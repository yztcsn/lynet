# lynet 与同类组网软件对比

> 数据口径：截至 2026-12-03，依据各项目官方网站 / 官方仓库文档整理。软件迭代很快，具体套餐与功能请以官网为准。
> 性能说明：除 lynet 自身的实测外，本对比不引用任何跨产品性能基准；不同网络环境下数字不可直接横比。

[English](COMPARISON_EN.md) · [Русский](COMPARISON_RU.md) · [返回主文档](README.md)

## 一句话结论

**lynet 的定位是「极简、可自建控制面、纯 P2P 的虚拟网卡组网」**：服务端只做注册 / 心跳 / 地址交换 / 打洞信令，**永远不转发你的业务数据**；打洞失败就是不通，没有中继兜底。Tailscale、ZeroTier 提供更完整的账号体系与中继兜底，WireGuard 只是底层协议需要自己搭控制面，EasyTier 则是去中心化并可借共享节点中转。

## 核心对比表

| 项目 | 架构与控制面 | 业务数据是否经过服务器 | 加密方式 | 自建服务端 | 支持平台 | 免费额度 / 授权 | 更适合 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **lynet** | 中心化心跳服务端 + P2P 数据面；服务端仅交换地址与打洞信令 | **否**。打洞失败即不通，无中继兜底 | 可选 AES-GCM / fast 模式；`raw_mode` 下为明文（性能优先） | 支持，提供 Linux amd64/arm64 一键安装包 | Linux、Windows（C++ / Go 无界面） | 源码公开；README 按「现状」提供，仓库未见明确 LICENSE | 想完全掌控控制面、只接受直连、脚本一键装机 |
| **Tailscale** | 控制面 + DERP 信令/中继，数据面为 WireGuard | 直连优先；直连不可用时可降级为 **DERP 中继**（流量仍为 WireGuard 加密，服务端无法解密） | WireGuard 端到端 | 官方为 SaaS；自建控制面通常借助 Headscale 等第三方项目 | Windows/macOS/Linux/iOS/Android 等 | 个人版免费（约 6 用户）；Standard 约 $8/用户/月、Premium 约 $18/用户/月 | 账号体系、ACL、跨云、移动客户端、需要中继兜底 |
| **ZeroTier** | 全球根服务器 + 网络控制器，偏 SD-WAN | 端到端加密；根服务器负责发现与认证 | 256 位端到端加密 | 支持自托管根服务器（偏企业 / 高合规场景） | Windows/macOS/Linux/iOS/Android 等 | 个人版免费 10 设备 / 1 网络（非商用），商用按设备计费 | 多虚拟网络、SD-WAN、移动端接入 |
| **WireGuard** | 只是 VPN 协议与内核实现，**没有控制面** | 不经过任何中心服务器；端点需自行配置 | WireGuard 加密 | 本身无需服务端，但密钥分发、端点发现、NAT 打洞都要自己解决 | Linux/Windows/macOS/Android/iOS | 内核组件 GPLv2，其他组件 MIT / BSD / Apache 2.0 / GPL | 追求极致性能与可控性、愿意手写配置 |
| **EasyTier** | Rust 实现的去中心化 mesh VPN，可用共享公网节点 | P2P 为主；也可通过共享节点中转 | WireGuard 加密，中转流量可用 AES-GCM | 支持自建公共节点 | Windows/macOS/Linux/Android（iOS 规划中） | LGPL-3.0（以官方仓库 LICENSE 为准） | 无公网 IP 组网、子网代理、多协议（WebSocket / QUIC） |

## 关键差异展开

### 1. 服务端是否转发流量 —— 这是最本质的区别

- **lynet**：服务端不写任何数据转发路径。它只告诉你「对端有哪些地址」，然后你和队友直接建立 UDP 隧道。好处是服务端带宽压力为零、隐私面小；代价是**遇到双方都是对称 NAT 等打不通的情况就没有备选路径**。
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

- **选 lynet**：你有一批 Linux/Windows 机器要快速组网，想自己掌控服务端，接受「要么直连、要么不通」，并且希望安装包里已经写好服务器地址、双击即装。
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
