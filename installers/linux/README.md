# lynet 一键包（Linux 服务端 / 客户端）

本目录同时包含 **服务端与客户端** 的一键安装所需文件，脚本会自动识别本机架构（amd64 / arm64）。

| 文件 | 说明 |
|---|---|
| `install.sh` | 一键安装：`sudo bash install.sh server` 或 `sudo bash install.sh client -s <服务器IP>` |
| `uninstall.sh` | 一键卸载：`sudo bash uninstall.sh`（`-k` 保留配置） |
| `lynet-linux-amd64` / `lynet-linux-arm64` | 客户端二进制 |
| `lynet-server-linux-amd64` / `lynet-server-linux-arm64` | 服务端二进制 |

## 一键安装服务端

```bash
sudo bash install.sh server
```

自动完成：生成随机网络密钥与配置（`/etc/lynet/server.json`）、systemd 服务 `lynet-server`（开机自启、崩溃重启）、TUN 内核提示、UDP 缓冲 sysctl 调优、防火墙放行 7788 TCP+UDP 与管理端口 19999，并打印密钥与客户端安装命令。

显式指定端口/网段/密钥：

```bash
sudo bash install.sh server -p 7788 -k 你的网络密钥
```

## 一键安装客户端

```bash
sudo bash install.sh client -s 服务器IP
```

只需给服务器地址，端口默认 7788；脚本会自动向服务端 `GET /api/join` 领取网络密钥（服务端 `open_join` 关闭时需用 `-k` 指定），节点名取主机名，模式 tun。

自动完成：二进制安装到 `/usr/local/bin`、配置 `/etc/lynet/lynet.json`、systemd 服务 `lynet`（开机自启）、`/dev/net/tun` 准备、UDP 缓冲调优、虚拟网卡 lynet0 与 `10.88.x.y` 地址（由服务端分配）。

## 服务管理

```bash
systemctl status lynet-server   # 服务端
systemctl status lynet          # 客户端
journalctl -u lynet -n 50       # 排错
lynet status / lynet peers      # 客户端状态与节点
lynet-server status / nodes     # 服务端状态与节点
```

## 一键卸载

```bash
sudo bash uninstall.sh          # 停服务、删服务/命令/防火墙/sysctl，删配置与状态
sudo bash uninstall.sh -k       # 保留 /etc/lynet 配置
```

云环境仍需在安全组放行 7788 TCP+UDP；`10.88.0.0/16` 不能与已有网络冲突。
