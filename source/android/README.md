# lynet Android 客户端

手机 / 平板通用的 lynet 虚拟局域网客户端，基于 Android `VpnService` 实现，**无需 root**。

## 功能

- 与现有 lynet 服务端 / Windows / Linux 客户端完全互通（协议、加密、报文格式一致）
- 自动领取网络密钥（服务端 `open_join` 开启时），或手动填写密钥
- UDP 打洞 P2P 直连，支持 raw/fast/完整加密三种报文模式自动协商
- 服务端只做地址协调，数据面纯 P2P；两端均为对称 NAT 时无法直连（已知限制）
- 前台服务常驻，状态栏显示连接信息
- 仅 `10.88.0.0/16` 网段流量走隧道，不影响设备正常上网
- 适配手机与平板（响应式布局）

## 安装

APK：`D:\code\netcon\release-assets\android\lynet-android-v1.0.apk`

```bash
adb install -r "D:\code\netcon\release-assets\android\lynet-android-v1.0.apk"
```

首次连接时系统会弹出 VPN 授权请求，请选择「允许」。

## 使用

1. 服务器地址：填写 `IP:端口`，例如 `YOUR_SERVER_IP:7788`（只填 IP 时默认端口 7788）
2. 节点名称：留空自动使用设备型号
3. 网络密钥：留空则自动从服务器领取；若服务端关闭了 `open_join`，需手动填写
4. 点击「连接网络」，连接成功后页面显示虚拟 IP 与节点列表

## 构建

环境：Android SDK（`E:\installed\android-sdk`，platform 34）、Gradle 8.4（`E:\installed\gradle-8.4-bin\gradle-8.4`）、JDK 17。

```bash
set JAVA_HOME=E:\installed\android-sdk\jdk-17.0.20+8
set ANDROID_HOME=E:\installed\android-sdk
E:\installed\gradle-8.4-bin\gradle-8.4\bin\gradle assembleDebug
```

产物：`app\build\outputs\apk\debug\app-debug.apk`

## 源码结构

| 文件 | 说明 |
| --- | --- |
| `MainActivity.java` | 配置界面与连接控制 |
| `LynetVpnService.java` | VPN 隧道、UDP 数据面、注册/心跳、打洞 |
| `Proto.java` | 与 Go `internal/proto` 兼容的报文封包/解包 |
| `Crypto.java` | HKDF-SHA256、AES-256-GCM |
| `X25519.java` | RFC 7748 X25519（纯 Java，兼容 API 24+） |
| `Api.java` | `/api/join`、`/api/register`、`/api/sync` HTTP 客户端 |
| `Prefs.java` | 设置与持久身份（16 位节点 ID + 密钥对） |

## 验证

- X25519 已通过 RFC 7748 全部标准测试向量
- 加密/封包已与 Go 版本做交叉验证：同一会话密钥派生出的 header mask 一致，Go 加密的报文 Java 可解密，反之亦然；full / fast / raw 三种模式均通过
