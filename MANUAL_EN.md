# lynet Detailed User Manual

> Version v1.0.34 · Applies to the Go client/server and the Android client
>
> Language: [简体中文](MANUAL.md) · English · [Русский](MANUAL_RU.md) · [日本語](MANUAL_JA.md) · [Français](MANUAL_FR.md)
>
> For a quick overview see [README_EN.md](README_EN.md); for a comparison with similar tools see [COMPARISON_EN.md](COMPARISON_EN.md).

This manual is a complete hands-on reference: installation, networking, commands, configuration, the admin UI and troubleshooting. If you are new, start with the Quick Start; when something breaks, jump straight to Troubleshooting.

---

## Contents

1. [Core concepts](#1-core-concepts)
2. [Installation](#2-installation)
3. [Quick start: network two machines in 3 minutes](#3-quick-start-network-two-machines-in-3-minutes)
4. [Command reference](#4-command-reference)
5. [Configuration reference](#5-configuration-reference)
6. [Connectivity modes and relays](#6-connectivity-modes-and-relays)
7. [Web admin interface](#7-web-admin-interface)
8. [Scenario guides](#8-scenario-guides)
9. [Troubleshooting](#9-troubleshooting)
10. [Security and privacy](#10-security-and-privacy)
11. [Appendix](#11-appendix)

---

## 1. Core concepts

lynet is a **direct-connection-first virtual LAN (VPN)** tool. It uses a TUN virtual interface to place machines in different locations into one IP subnet (`10.88.0.0/16`). Nodes prefer direct UDP connections and fall back to relays when direct paths fail.

Understanding these terms makes the rest of the manual — and troubleshooting — much clearer:

| Term | Meaning |
| --- | --- |
| **Heartbeat / coordination server** | Handles node registration, virtual IP assignment, address exchange, punch signaling and relay config delivery. By default it carries none of your traffic. |
| **Virtual IP** | The `10.88.x.y` address assigned when you join. Nodes reach each other by this address regardless of physical location. |
| **Direct connection (P2P)** | An encrypted UDP channel between two nodes; traffic touches no third party. |
| **Punching (NAT traversal)** | Nodes behind different private networks send packets simultaneously to open paths through their NATs. Required on most home/corporate networks. |
| **Public-IP node** | A node with its own public IP and a fixed UDP listen port (e.g. a cloud VM). Others can reach it directly without punching. |
| **Relay** | When direct fails, another online node (client relay) or the server (server relay) forwards encrypted envelopes. Server relays never decrypt. |
| **End-to-end encryption** | X25519 key exchange + HKDF-SHA256 + AES-256-GCM. Even via server relay, the server cannot see plaintext. |
| **Node identity** | An X25519 key pair persisted in `identity.json`. Keep this file across reinstalls to keep your virtual IP and identity. |

**Data path overview**:

```
Node A ──encrypted direct UDP── Node B          (default, best)
Node A ──client relay X────── Node B          (A/B cannot connect directly, X reaches both)
Node A ──server relay────── Node B          (symmetric NAT / CGNAT fallback)
```

---

## 2. Installation

### 2.1 Windows client (Go headless, recommended)

1. Download `lynet-client-windows-go-headless.zip` from the Release and extract it anywhere.
2. Edit the top of `install.bat` if you need a different server:
   ```bat
   set "SERVER=203.0.113.100:7788"
   ```
3. **Right-click `install.bat` → Run as administrator**.

The installer automatically: fetches the network secret from the server → generates node config → creates a Wintun adapter `lynet` (MTU 1400) → assigns a virtual IP → allows ICMP / UDP 7789 inbound → registers a SYSTEM scheduled task (boot start + 5-minute watchdog).

**Verify** in an administrator PowerShell:

```powershell
lynet status
lynet ip
```

**Uninstall**: right-click `uninstall.bat` → Run as administrator. Config and identity are kept by default; to remove everything:

```powershell
powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig
```

> The uninstaller does not remove the Wintun adapter (to avoid deleting another client's interface). Remove the `lynet` adapter in Device Manager if needed.

### 2.2 Linux client (amd64 / arm64)

Download `lynet-client-linux-amd64.tar.gz` or `lynet-client-linux-arm64.tar.gz` from the Release, extract, then:

```bash
cd lynet-client-linux-*
sudo bash install.sh client -s 203.0.113.100:7788
```

For a self-hosted server with `open_join` disabled, pass the secret:

```bash
sudo bash install.sh client -s <server-ip>:7788 -k <network-secret>
```

The installer creates a kernel TUN adapter `lynet`, assigns a virtual IP, registers the `lynet` systemd service (`Restart=always`) and tunes UDP buffers.

**Verify**: `lynet status` / `lynet peers` / `lynet ip`

**Uninstall**: `sudo bash uninstall.sh`

### 2.3 Self-hosted server (optional)

For a fully private network, on a Linux host with a public IP:

```bash
cd server/linux
sudo bash install.sh server
```

The installer generates a random network secret, writes `/etc/lynet/server.json`, registers the `lynet-server` systemd service, opens TCP+UDP 7788 and TCP 19999, and sets the subnet to `10.88.0.0/16`. It prints the secret and admin URL at the end.

Custom port or secret:

```bash
sudo bash install.sh server -p 7788 -k <custom-secret>
```

### 2.4 Android client

Install `lynet-android-v1.0.34.apk` and enter the server address and network secret on first launch. The APK is debug-signed and intended for internal installation.

---

## 3. Quick start: network two machines in 3 minutes

Two machines (A: Windows, B: Linux), both using the default public heartbeat server:

**Step 1: install the client on both** (see Section 2).

**Step 2: get A's virtual IP**:

```powershell
lynet ip
```

Output looks like `10.88.0.5`.

**Step 3: list nodes on A**:

```powershell
lynet peers
```

You should see B and its virtual IP (e.g. `10.88.0.6`). "Direct" = yes means the tunnel is up.

**Step 4: reach each other**:

```powershell
ping 10.88.0.6
ssh user@10.88.0.6
```

From now on A reaches any port on B exactly as if they were on the same LAN.

> If a peer always shows "no", jump to [Section 9 Troubleshooting](#9-troubleshooting). Most cases are firewall or symmetric NAT; a relay in the admin UI resolves them.

---

## 4. Command reference

### 4.1 Client commands

Running `lynet` with no arguments opens the interactive shell; type `help` to list commands.

| Command | Purpose |
| --- | --- |
| `lynet start` | Start the background node |
| `lynet stop` | Stop the background node |
| `lynet restart` | Restart the background node |
| `lynet status` | Local status: virtual IP, server connectivity, online peers, last error |
| `lynet peers` | List peers: virtual IP / platform / version / direct / RTT / relay source |
| `lynet ip` | Print only the local virtual IP (script-friendly) |
| `lynet init [args]` | Generate a config file (installer normally does this) |
| `lynet version` | Show version |
| `lynet run` | Run in the foreground (used by the system service) |
| `lynet` | Open the interactive shell |

`init` options:

| Option | Meaning |
| --- | --- |
| `-server <host:port>` | Server address |
| `-secret <secret>` | Network secret |
| `-name <name>` | Node name |
| `-mode tun\|proxy` | Run mode |
| `-socks <addr>` | SOCKS5 listen address in proxy mode |
| `-listen <port>` | Local UDP listen port (default 7789) |
| `-iface <name>` | TUN device name |
| `-notray` | Run without tray UI |
| `-forward <mapping>` | Port mappings, comma-separated |
| `-config <path>` | Config file path (global option) |

**Interactive commands**: `status`, `peers`, `ip`, `start`, `stop`, `restart`, `version`, `help`, `exit`.

### 4.2 Server commands

| Command | Purpose |
| --- | --- |
| `lynet-server status` | Service status + online peers |
| `lynet-server nodes` | Node table (ID / name / virtual IP / platform / version / online) |
| `lynet-server start` | Start service (systemd) |
| `lynet-server stop` | Stop service |
| `lynet-server restart` | Restart service |
| `lynet-server logs [lines]` | Recent logs (default 50 lines) |
| `lynet-server version` | Show version |
| `lynet-server run [-config path]` | Run in the foreground (used by systemd) |

---

## 5. Configuration reference

### 5.1 Client config

Windows: `C:\ProgramData\lynet\lynet.json`; Linux: `/etc/lynet/lynet.json`. Identity keys are in `identity.json` alongside it.

| Field | Default | Meaning |
| --- | --- | --- |
| `server` | — | Server address `host:port` (TCP/UDP same port) |
| `secret` | — | Network secret, must match the server |
| `name` | hostname | Node name |
| `mode` | `tun` | `tun` (virtual NIC) or `proxy` (SOCKS5) |
| `listen` | `7789` | Local UDP listen port; 0 = random |
| `mtu` | `1400` | MTU, must match on both ends; do not exceed 1420 over 1500-byte Ethernet |
| `fast_mode` | `true` | Encrypt/authenticate headers only, payload plaintext — low CPU. `false` restores full AES-GCM |
| `raw_mode` | `true` | With peers that also advertise raw support, disables all encryption; otherwise falls back to fast_mode |
| `aggressive_punch` | `true` | Port prediction + random scan + prflx confirmation — necessary for symmetric NAT |
| `blocked_ports` | `[9993]` | Ports forbidden through TUN, prevents loops with other overlay tools |
| `exclude_networks` | `172.16/12,10.147/16,10.242/16` | Networks excluded from punch candidates, prevents tunnel-in-tunnel loops |
| `lan_networks` | `[]` | Extra networks treated as local LAN, preferred during punching |
| `forwards` | `[]` | Proxy-mode port mappings, e.g. `13389=10.88.0.2:3389` |
| `socks` | — | SOCKS5 listen address in proxy mode |
| `token` | auto | Node ownership token issued by the server — **do not edit manually** |
| `migration_seq` / `migration_target` | — | Server migration state, maintained automatically |

> Run `lynet restart` after editing. `token` and the identity file are ownership credentials — keep them across reinstalls to retain your virtual IP.

### 5.2 Server config

Location: `/etc/lynet/server.json`.

| Field | Default | Meaning |
| --- | --- | --- |
| `secret` | generated at install | Network secret, clients must match |
| `listen` | `:7788` | Listen address, TCP + UDP same port |
| `cidr` | `10.88.0.0/16` | Virtual subnet, must not overlap existing networks |
| `advertise` | auto | Externally advertised address; set public IP manually when behind NAT |
| `state_path` | `/var/lib/lynet/state.json` | State persistence path |
| `admin_listen` | `127.0.0.1:19999` | Web admin listen address |
| `open_join` | `true` | Allow fetching the secret with just the server address; when off, clients need `-k` |
| `lease_ttl_hours` | `168` (7 days) | Lease lifetime; offline peers lose their IP after timeout; negative = never expire |

> Run `lynet-server restart` after editing. To expose the admin UI publicly, set `admin_listen` to `0.0.0.0:19999` and **set a strong password first**.

---

## 6. Connectivity modes and relays

The node table's "Relay" column offers three choices, listed here with the four connectivity modes:

| Choice | Meaning | Typical use |
| --- | --- | --- |
| **Direct (no relay)** | Never relay; overrides the global fallback | Good network conditions, lowest latency |
| **★ Server relay / pick client peer** | Always use the chosen relay | Explicit choice when direct fails |
| **Follow default** | Obey the global "Default server relay" switch | Let the network adapt automatically |

**Four connectivity modes**:

1. **Direct**: server only exchanges addresses and punch signaling. Both sides punch simultaneously (prflx feedback + ±8 port prediction + IPv6 helper); lowest latency.
2. **Client relay**: an online node reachable from both ends forwards traffic. Useful when A↔B and B↔C work but A↔C does not. Relay nodes need **v1.0.18+**.
3. **Server relay**: server forwards `LYR`/`LYF` envelopes without decrypting. For symmetric NAT / CGNAT on both ends.
4. **Default server relay**: global fallback used when direct fails and no explicit relay is set.

**v1.0.34 behavior**: setting relay back to "Direct (no relay)" makes the server drop residual relay packets immediately — no heartbeat or cache expiry wait. Every relay change increments `RelayEpoch`, delivered with heartbeats; clients clear their local route cache on receipt.

**Public-IP nodes need no punching**: for nodes with a public IP and a fixed UDP listen port (default 7789), the server delivers their public endpoint with heartbeats. Other nodes treat it as the highest-priority candidate and send straight to it, without waiting for a punch rendezvous.

---

## 7. Web admin interface

After installing a self-hosted server, open `http://<server-ip>:19999`. **Create an admin account on first open**; after 15 minutes idle you must re-enter the password (to obtain a `lynet_reauth` cookie) for sensitive operations.

The admin UI has three tabs:

### 7.1 Node management

- **Sorting**: status, name, virtual IP, platform, version, public address, joined, last seen and relay — all 9 columns are clickable. Click to cycle ascending ▲ → descending ▼ → off. Virtual IP sorts numerically and version is version-aware (`1.0.9 < 1.0.33`).
- **Rename / change IP / disable / delete**: select nodes then act. Deleting immediately releases the virtual IP; clients hot-update within 10 seconds.
- **Batch release**: select several nodes to return their IPs to the pool.
- **Relay dropdown**: choose one of the four relay modes per node.
- **Global switch**: "Default server relay" controls the fallback.
- **The three most recently joined nodes** are highlighted red / green / blue for easy identification.

### 7.2 Punch matchmaking log

Records the paths, endpoints, rounds and outcomes of punch attempts for each pair, plus prflx endpoint feedback. This is the first place to look when investigating "why are these two nodes not direct?".

### 7.3 Server migration

Re-enter the admin password, then deliver a new heartbeat server address `IP[:port]` (omit the port to use the server's listen port). Config persists in `state.json`. Clients receiving the migration re-fetch the secret, clear state and register with the new server. If the old server is unreachable, clients parse a fallback address from the built-in discovery page.

> The admin UI sees only metadata and cannot decrypt any traffic.

---

## 8. Scenario guides

### 8.1 Connecting two offices

Install a client on one machine in each office (public IPs are a bonus) pointing at the same heartbeat server. Then `ping` the other's virtual IP. A node with a public IP automatically becomes the preferred direct target for others.

### 8.2 Reaching a port on a remote machine (proxy mode)

When a TUN adapter is not an option (no root, containers), use `proxy` mode with port mappings:

```json
{
  "mode": "proxy",
  "socks": "127.0.0.1:1080",
  "forwards": ["13389=10.88.0.2:3389"]
}
```

Now local `127.0.0.1:13389` forwards to port 3389 on `10.88.0.2` in the network.

### 8.3 Avoiding loops with other VPN tools

If ZeroTier / Docker overlays are already running, keep the defaults `blocked_ports: [9993]` and `exclude_networks`. Otherwise a peer's overlay address may be picked as a punch candidate, creating a tunnel-in-tunnel traffic loop.

### 8.4 Server migration

In the "Server migration" tab, re-enter the admin password and fill in the new server address. All online clients receive the migration and switch automatically. Complete this before taking the old server offline, otherwise clients will use the built-in discovery page to find the new address.

### 8.5 Bulk-deploying Windows clients

Use the `lynet-client-windows-go-headless` package: set the `SERVER` line in `install.bat`, then deploy silently. The script registers a SYSTEM scheduled task with no window or tray, and recovers within 5 minutes of a crash.

---

## 9. Troubleshooting

### 9.1 Quick decision tree

```
Does lynet status show connected to the server?
├─ No  → check server address, reachability, firewall, server health
└─ Yes → does lynet peers show "Direct = yes" for the peer?
    ├─ Yes but ping fails → check OS firewall / ICMP / TUN adapter
    └─ No → are both peers behind symmetric NAT / CGNAT?
        ├─ Yes → select "Server relay" in admin UI or enable global fallback
        └─ No → check the "Punch matchmaking log" for the failure reason
```

### 9.2 FAQ

**Q: Can I use it without a public IP / behind NAT?**
Yes, that is the design goal. Clients connect out to the server and punch through to each other; no inbound ports needed.

**Q: Why does `lynet peers` always show "no"?**
Two symmetric-NAT peers (some 4G/5G, corporate egress) cannot punch in pure P2P. Select "Server relay" for that node in the admin UI.

**Q: I have an IP but cannot ping the peer?**
Check the OS firewall allows ICMP and the `lynet` adapter. The Windows installer allows this automatically; a fresh system classified as "Public network" needs changing to "Private".

**Q: Shows direct but ping fails?**
Check `lynet peers`: does RTT have a value and is the "peer address" column populated? "Direct = no + empty address" means no active path was ever established (no reply ever arrived) — typically a symmetric-NAT reply-path issue; a relay is the reliable fix.

**Q: Can the server see my traffic?**
By default no — it only handles registration, heartbeats and address exchange. Even with server relay selected, it only forwards encrypted envelopes.

**Q: What happens if the heartbeat server goes down?**
Established direct links are unaffected (data does not traverse the server); nodes re-register automatically once it recovers.

**Q: Does it conflict with ZeroTier / Tailscale?**
No — lynet uses its own virtual adapter. The only risk is subnet overlap; change the server's `cidr`.

**Q: Server logs say "request parse failed"?**
Ensure client and server versions are compatible; newer servers use `default` tags for missing fields from old clients.

### 9.3 Collecting diagnostics

When reporting a problem, include:

```powershell
lynet version
lynet status
lynet peers
```

Windows log: `C:\ProgramData\lynet\lynet.log`; Linux: `journalctl -u lynet -n 200 --no-pager`. Server: `lynet-server logs 200`.

---

## 10. Security and privacy

- **End-to-end encryption**: X25519 static key pair → HKDF-SHA256 session key → AES-256-GCM authentication. Server relays never decrypt.
- **Network secret**: `secret` is the join credential. The public heartbeat server has `open_join` enabled, so anyone knowing the address can fetch the secret — nodes on the same server are visible to each other. Restrict sensitive services with the OS firewall.
- **Admin UI**: listens on `127.0.0.1:19999` by default. If exposed, set a strong password and ideally use a reverse proxy with HTTPS.
- **Firewall**: allow only necessary ICMP and UDP 7789; do not classify the `lynet` adapter as a "Public network".
- **Production**: prefer a self-hosted server over the public heartbeat server.

---

## 11. Appendix

### 11.1 Default ports

| Port | Purpose |
| --- | --- |
| TCP 7788 | Registration / heartbeat / API |
| UDP 7788 | Punch signaling / server relay |
| UDP 7789 | Node-to-node data plane |
| TCP 19999 | Web admin (self-hosted server) |

### 11.2 File paths

| Item | Windows | Linux |
| --- | --- | --- |
| Client config | `C:\ProgramData\lynet\lynet.json` | `/etc/lynet/lynet.json` |
| Identity keys | `C:\ProgramData\lynet\identity.json` | `/etc/lynet/identity.json` |
| Status file | `C:\ProgramData\lynet\status.json` | `/var/lib/lynet/status.json` |
| Log | `C:\ProgramData\lynet\lynet.log` | `journalctl -u lynet` |
| Server config | — | `/etc/lynet/server.json` |
| Server state | — | `/var/lib/lynet/state.json` |

### 11.3 Directory layout

```
github_release/
├── README.md / README_EN.md / README_RU.md / README_JA.md / README_FR.md
├── MANUAL.md / MANUAL_EN.md / MANUAL_RU.md / MANUAL_JA.md / MANUAL_FR.md   # this manual
├── COMPARISON.md / COMPARISON_EN.md / COMPARISON_RU.md                      # comparisons
├── server/linux/               # self-hosted server
├── client/linux/               # Linux client
├── client/windows-go-headless/ # Windows Go headless client
├── installers/                 # one-click packages
└── source/                     # full source (sanitized)
```

### 11.4 Links

- Project: https://github.com/yztcsn/lynet
- Latest release: https://github.com/yztcsn/lynet/releases/tag/v1.0.34
- Comparisons: [COMPARISON_EN.md](COMPARISON_EN.md)

---

**lynet Detailed User Manual** · v1.0.34 · Project: yztcsn
