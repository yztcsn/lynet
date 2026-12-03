# lynet C++ Windows 客户端

用 MinGW64 编译的 Windows 客户端，目标是在保持协议互通的前提下降低数据面 CPU，并补齐 Go 客户端的功能。

## 目录

- `src/main.cpp`：注册/同步、打洞、raw/加密/Fast 封包、Wintun、CLI、status
- `src/crypto.cpp`：X25519（libsodium）、SHA256/HMAC/HKDF、AES-256-GCM（BCrypt）
- `src/json.h`：轻量 JSON 解析
- `src/stream.cpp`：InnerStream 可靠流（帧/序号/确认/重传/窗口）
- `src/proxy.cpp`：SOCKS5（CONNECT）与 TCP 端口映射
- `src/ctl.cpp`：`/ctl/ping`、`/ctl/status`、`/ctl/stop` 与 status.json
- `src/wintun.h`：Wintun SDK 头文件
- `build.bat`：构建脚本；`dist/`：发布目录

## 编译

```bat
build.bat
```

`build.bat` 会依次尝试 `E:\installed\mingw64`、`D:\codeEnv\mingw64`，再退回 PATH 中的 `g++`。链接：`ws2_32 iphlpapi winhttp bcrypt`。

## 运行依赖

`dist/` 内已包含：`lynet-cpp.exe`、`wintun.dll`、`libsodium.dll`、MinGW 运行库。
配置和身份沿用 Go 客户端：`C:\ProgramData\lynet\lynet.json`、`identity.json`。

## 安装（Windows）

C++ 版是绿色版，无需编译环境。两种安装方式：

**方式一：一键安装（推荐）**
右键 `install.bat` → 以管理员身份运行（**不要直接双击 ps1**，系统执行策略会拦截）。脚本会自动：向服务器 `GET /api/join` 领取网络密钥（服务端 `open_join` 默认开启，只需服务器地址）、写入 `C:\ProgramData\lynet\lynet.json`（节点名取计算机名）、注册 `lynet-cpp` SYSTEM 计划任务（开机自启、崩溃自动重启），然后**等虚拟网卡真正出现**再做三件关键事：把网卡从默认的「公用网络」改为「专用网络」、放行该网卡入站与 ICMP ping、补上虚拟网段路由——全新虚拟机上缺这几步会表现为"装完显示 IP 但 ping 不通对端"。最后校验网卡实际地址并打印。
也可用命令行指定：`powershell -ExecutionPolicy Bypass -File install.ps1 -Server YOUR_SERVER_IP:7788`；服务端关闭了免密钥加入时追加 `-Secret <密钥>`。
安装结束会自动做连通性自检（挑一个在线节点 ping），并打印 `网卡就绪` 状态。`lynet-cpp.exe status` 新增 `tun_ready` 字段：为"否"表示虚拟网卡地址读回校验失败（多见于 Wintun 驱动首次安装未生效，需重启或管理员手动跑一次），此时虚拟网络不可用——即使 status 里能看到虚拟 IP。


**快捷命令（安装脚本自动配置）**

安装会把 `C:\Program Files\lynet-cpp` 写入系统 PATH，并在该目录生成 `lynet.cmd` / `lynetc.cmd` 两个包装脚本。**新开一个命令行窗口**（cmd 或 PowerShell）即可直接使用短命令：

| 命令 | 作用 |
|---|---|
| `lynet status` | 运行状态、虚拟 IP、在线对端数、网卡是否就绪 |
| `lynet peers` | 对端列表与「直连 / RTT / 对端地址」 |
| `lynet ip` | 本机虚拟 IP |
| `lynet restart` | 重启客户端进程 |
| `lynet run` | 前台运行（调试用，Ctrl+C 退出） |

不带参数直接敲 `lynet` 等价于 `lynet status` 并暂停等待按键，适合 Win+R 运行框或开始菜单里直接打开。

同时装了 Go 版（其 `lynet.exe` 也在 PATH 中）时，`.exe` 优先于 `.cmd`，`lynet` 会指向 Go 客户端；此时用 `lynetc` 明确调用 C++ 客户端。包装脚本内部切到 UTF-8 代码页并在退出后恢复，避免中文乱码影响后续命令。

**开始菜单入口**：安装会在 `C:\ProgramData\Microsoft\Windows\Start Menu\Programs\` 下放一个 `lynet.cmd`，按 Win 键输入 `lynet` 回车即可打开状态窗口（显示虚拟 IP、在线对端、网卡是否就绪，并停留等待按键）。卸载时一并删除。


> 选路说明：同一 NAT 下的节点，服务端会同时下发公网观测地址和私网 local 地址。客户端不再按静态网段分数死守某个地址——活跃路径超过 3 秒无回包即切换到实际能回包的地址，并同时向所有候选发散打洞包；服务端下发的离线节点历史地址不再加入候选（这些地址是黑洞且私网分数高，会造成"有 IP 但 ping 不通对端"）。`lynet-cpp.exe peers` 的"直连/对端地址"列可用于确认实际使用的路径。

> **激进打洞（v1.0.2，默认开启）**：候选地址全部打不通、双向静默超过 8 秒时，每轮额外向对端公网地址发 96 个探测包——先打观测端口 ±1…±8（家用/企业 NAT 常按 +1 递增分配外部端口），其余在 1024–65535 随机取样；单次窗口 40 秒、随后冷却 25 秒，约 96 包/秒/对端。对端收到后 PONG 回到**包的来源地址**（peer-reflexive），命中的新路径立刻转正。这是对称型 NAT / CGNAT 下纯 P2P 唯一可行的穿透手段；写 `"aggressive_punch": false` 可关闭。
**卸载**：右键 `uninstall.bat` → 以管理员身份运行，自动停止进程与计划任务、删除防火墙规则及程序目录，默认保留 `C:\ProgramData\lynet` 的配置与节点身份（重装后身份不变）。需要彻底清理时运行 `powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig`。

> 虚拟 IP 不需要预先填写：客户端用领取到的密钥向服务端注册，服务端分配后写进 Wintun 网卡。注册失败时客户端会重试并退出（由计划任务拉起），不会用默认 IP 强行配置网卡，避免多个节点撞 IP 导致互相访问不了。首次安装若提示 Wintun 驱动未就绪，手动跑一次 `lynet-cpp.exe run` 或重启后再装。

**方式二：手动（其它机器）**
1. 把整个 `dist/` 目录复制到目标机器，例如 `C:\Program Files\lynet-cpp`（exe 和 4 个 DLL 必须同目录）。
2. 在 `C:\ProgramData\lynet\` 放好 `lynet.json` 和 `identity.json`。**直接复用原 Go 客户端的这两个文件**，节点 ID、虚拟 IP、密钥都不变；新机器需从已注册节点复制，否则会分配新节点。
3. 停掉旧的 Go 版：管理员执行 `Disable-ScheduledTask -TaskName lynet; Stop-Process -Name lynet -Force`。
4. 前台试跑：`lynet-cpp.exe run`（窗口不关就一直运行，日志直接输出）。确认能注册、能 ping 后按 Ctrl+C 退出。
5. 常驻：管理员执行 `lynet-cpp.exe start`（后台进程），或用 `install.ps1` 注册成开机自启的 SYSTEM 计划任务。
6. 验证：`lynet-cpp.exe status`、`lynet-cpp.exe ip`、`ping <对端虚拟IP>`。

> 注意：`identity.json` 决定节点身份，复制后不要在两台机器同时在线，否则服务端会踢掉其中一个。

## CLI

```
lynet-cpp [run|start|stop|restart|status|peers|ip|version|help]
```

后台运行用 `start/stop/restart`；`run` 为前台运行（带日志输出）。

## 已实现

- HTTP `/api/register`、`/api/sync`、`LYS` UDP 地址观测
- UDP 打洞、Keep 协商（`raw=1`/`fast=1`）、候选地址交换
- Raw / 全加密 / Fast 三种报文的收发
- `blocked_ports` 双向过滤
- 多路径评分与切换、12 秒直连超时、Ping/Pong RTT
- 私网候选无回包自动降级（6 秒无 PONG/数据即降 30 秒，让公网地址接管）
- Wintun 收发与 IP/MTU 自动配置
- 控制接口 11079、status.json、CLI 子命令
- proxy 模式：SOCKS5 CONNECT、TCP 端口映射、InnerStream 可靠流框架

## 长时间下载掉速修复

下载一段时间后掉到几十 KB/s、再慢慢恢复，主要来自三个叠加因素，已在本版修复：

1. 探测包（PUNCH/KEEP/PING）只证明单向可达，旧逻辑却允许它们按静态分数接管
   `active`，可能把 ACK 发进不可达的私网路径。现在只有 PONG 和真实数据包能
   切换 `active`；探测包仅加入候选列表。
2. 保活原来握着全局 peer 锁向每个节点的全部候选群发 PUNCH+PING，2 秒一次，
   既阻塞收包线程又在上行产生突发，延迟/丢弃本机 ACK。现在先快照、锁外发包；
   已直连节点只往 `active` 发 KEEP/PING，全部直连后探测间隔降到 6 秒。
3. 每包多次堆分配（封包、解包、TUN 转发）改为复用线程本地缓冲；Wintun 读循环
   批量排空，并在清事件后重取一次以消除 50ms 唤醒竞态；UDP 缓冲提升到 16MB。

`status.json` 新增 `rx_pkts` / `tx_pkts` / `udp_drop` / `tun_drop` / `local_nets`
便于验证：正常传输时两个 drop 应长期为 0，`local_nets` 应保持个位数且不随时间增长。

## 直连一直显示「否」修复

多个站点常用同一私网段（典型都是 `192.168.1.0/24`）。对端上报的私网地址在本机
看起来「同网段」（评分 3/4），但它只在对端本地可达，我们发的包全部进黑洞，该候选
却长期占着最高优先级。现在每个候选地址都记录「最近一次探测 / 最近一次回包」：

- 私网候选连续 **6 秒**只有出包、没有 PONG 或真实数据，评分降到 **0**（低于任何
  公网地址 1 分），公网地址因此可以接管；
- 降级只持续 **30 秒**，到期重新给机会，链路恢复后收到 PONG/数据即刻恢复原分数；
- 公网候选永不降级（它是兜底路径）；日志会打印
  `私网候选 x.x.x.x:port 连续 6s 无回包，降级 30s 优先走公网`。

## 实测

| 指标 | Go 客户端 | C++ 客户端 |
|---|---|---|
| 下载吞吐 | 109 MB/s | **112 MB/s** |
| CPU（单核占比） | 84.5% | **29.8%** |
| ping 10.88.0.6 | 1ms | 1ms |

## 已知限制

- proxy 模式下 SOCKS5 能完成握手和 Open/OpenOK/Ack 控制帧，但**数据流转发尚未完全打通**，暂时不建议作为生产代理使用。
- 托盘图标未实现（对应 Go 的 headless 版本）。
- 未实现 Fast 掩码收发在 proxy 模式下的特殊路径（tun 模式已验证）。
