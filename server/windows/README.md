# lynet 服务端一键包（Windows）

目录内容：

| 文件 | 说明 |
|---|---|
| `lynet-server.exe` | 服务端程序（v1.0.7 及以后随发布包提供） |
| `install.bat` | **一键安装**：右键 → 以管理员身份运行 |
| `install.ps1` | 安装逻辑（PowerShell，可带参数） |
| `uninstall.bat` | **一键卸载**：右键 → 以管理员身份运行 |
| `uninstall.ps1` | 卸载逻辑 |

## 安装

1. 把本目录整个拷到目标机器（不要只拷 exe）。
2. 右键 `install.bat` → 以管理员身份运行。
3. 安装完成后窗口会显示 **网络密钥** 与节点端口，把它交给客户端即可；客户端安装时会自动向服务端领取，一般无需手输。

安装脚本自动完成：

- 程序复制到 `C:\Program Files\lynet-server`
- 生成 `C:\ProgramData\lynet\server.json`（首次自动生成随机密钥；重复运行保留密钥/网段/管理员账户）
- 注册 Windows 服务 `lynet-server`（开机自启、崩溃后自动重启由服务管理器负责）
- 添加防火墙规则：服务端端口 7788 的 TCP + UDP（管理界面只监听 `127.0.0.1`，不对公网开放）
- 把安装目录写入系统 PATH，可直接敲 `lynet-server status`

带参数安装：

```
install.bat -Port 7788 -Cidr 10.88.0.0/16 -Secret 自定义密钥 -Advertise 1.2.3.4:7788
```

常用参数：

| 参数 | 默认值 | 说明 |
|---|---|---|
| `-Port` | 7788 | TCP/UDP 服务端口 |
| `-Cidr` | 10.88.0.0/16 | 虚拟网段（需与客户端一致） |
| `-Secret` | 自动生成 | 网络密钥；留空则保留旧配置或随机生成 |
| `-Advertise` | 自动推断 | 对外通告地址，NAT/多网卡环境可显式指定 |
| `-AdminPort` | 19999 | Web 管理端口（仅本机） |
| `-NoStart` | 关 | 只安装不启动 |
| `-ResetConfig` | 关 | 忽略旧配置重新生成（会丢失密钥与管理员账户） |

## 卸载

右键 `uninstall.bat` → 以管理员身份运行。默认保留配置与节点数据（方便重装升级）；要一并删除：

```
uninstall.bat -RemoveData
```

## 管理

```
lynet-server status      服务状态 + 节点
lynet-server nodes       节点列表
lynet-server restart     重启（或 services.msc 里重启 lynet-server 服务）
lynet-server logs        日志
```

云部署记得在安全组放行 **7788 TCP + UDP**；管理界面仅本机访问，如需远程管理请自行调整 `admin_listen` 并加访问控制。
