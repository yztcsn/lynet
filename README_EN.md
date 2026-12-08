# lynet Virtual LAN — Site-to-Site Networking

> 🏠 **Homepage**: [https://lynet.1yz.me](https://lynet.1yz.me) · **GitHub**: [github.com/yztcsn/lynet](https://github.com/yztcsn/lynet) · **Author**: yztcsn
>
> Self-hosted server supported (or the author's heartbeat server, ready out of the box), no port forwarding needed - install the client and machines `ping` / `ssh` / reach any port as if in the same rack. **Three core strengths**: engineering-grade NAT traversal (parallel candidates + simultaneous punching + ±64 port prediction, high direct-connect rate across common NATs), multi-tier relay fallback (only when needed, never decrypted), and multiple heartbeat servers + 255 isolated segments (any topology, join by name).
>
> 中文: [README.md](README.md) · Русский: [README_RU.md](README_RU.md) · 日本語: [README_JA.md](README_JA.md) · Français: [README_FR.md](README_FR.md)

| Comparison with | 中文 | English | Русский |
| --- | --- | --- | --- |
| Tailscale / ZeroTier / WireGuard / EasyTier | [查看](COMPARISON.md) | [View](COMPARISON_EN.md) | [Смотреть](COMPARISON_RU.md) |

| Detailed user manual | 中文 | English | Русский | 日本語 | Français |
| --- | --- | --- | --- | --- | --- |
| Links | [阅读](MANUAL.md) | [Read](MANUAL_EN.md) | [Читать](MANUAL_RU.md) | [読む](MANUAL_JA.md) | [Lire](MANUAL_FR.md) |

> ## 🆕 What's new in v2.0.7: targeted client updates + NAT traversal engine + relay fallback + multi-server & multi-segment
>
> - **Admin UI**: wider client-update panel with name/IP search; relay picker now hides machines that cannot connect directly, keeping only server relay, directly reachable peers, follow-default and direct.
>
> - **Targeted client updates**: the "Client update" tab in the admin page uploads Windows / Linux installers and computes SHA256, then pushes an update along heartbeats to the nodes you select — **only selected clients** download, verify, replace themselves and restart. Unselected nodes are untouched.
> - **Four connectivity modes**: direct by default; when blocked, pick a "client relay" (any online peer forwards) or "★ Server relay" (the server blindly forwards envelopes) in the admin page, or enable the global "Default server relay" switch as a fallback. Priority: direct > explicit client relay > explicit server relay > default switch.
> - **Cut off immediately**: once "Direct" is selected in the admin page, the server drops leftover relay packets at once — no waiting for client heartbeats or cache expiry (server logic).
> - **Admin page**: the "Join time" column is sortable (tri-state); the last three joined nodes are highlighted red / green / blue; the relay dropdown offers server relay and a default switch.
> - **Process watchdog**: Windows one-click package uses a "startup + every 5 minutes" dual trigger with `IgnoreNew`, recovering from a crash in at most 5 minutes; Linux systemd keeps `Restart=always`.
> - **Bidirectional matchmaking**: both sides punch simultaneously, ICE-style prflx endpoint feedback, ±64 port prediction, IPv6 auxiliary channel; the Web admin "matchmaking log" shows how each pair connected.
>
> Download: `client/` (Windows Go-headless, Linux), `installers/` (one-click packages), `lynet-android-v2.0.7.apk` (signed). See the [Release notes](https://github.com/yztcsn/lynet/releases/tag/v2.0.7)。

lynet is a **direct-first virtual LAN** tool. It uses a TUN virtual adapter to place machines in one subnet (`10.88.0.0/16`), and peers prefer direct UDP connections. When direct fails, a client or server relay can be selected in the admin page; end-to-end encryption always applies.

By default the public server is only a **signaling / heartbeat server**: node registration, virtual IP allocation, address exchange, NAT hole-punching and relay configuration delivery — it **never touches your traffic**. When punching fails, the administrator can select a client relay or a server relay in the Web admin page. Even with a server relay, the server only **blindly forwards `LYR`/`LYF` envelopes without decrypting them**; end-to-end AES-256-GCM stays between the peers, so the server sees no plaintext.

## Three Core Strengths

lynet's edge comes down to three things: **it punches through** (P2P direct), **it falls back safely** (relay), and **it fits any topology** (multiple servers + multiple segments).

### 1. Engineering-grade NAT traversal - direct first, high success rate

- **Parallel candidates**: local interface addresses, the server's STUN-style observed public address, and peer-reflexive addresses reported back by peers - no single-address dependency.
- **Simultaneous bidirectional punching**: both sides send UDP packets to each other's candidates at the same time (ICE-style symmetric open), covering home routers and enterprise NATs.
- **±64 port prediction**: guesses incrementing / decrementing mappings of symmetric NATs, greatly widening the range of punchable NAT combinations.
- **Endpoint scoring**: candidates are ranked by real packet RTT and success rate; the active path is only taken over by real data / PONG. Dead candidates are downgraded after a 6s timeout with a 30s cooldown.
- **Re-punch on staleness**: if the active path sees no reply for 3s, packets fan out to all candidates again.
- **Public nodes skip punching**: nodes with a public IP are flagged by the server and go straight to top priority; a same-port IPv6 UDP auxiliary channel runs alongside IPv4 and degrades silently when IPv6 is unavailable.
- **Result**: the vast majority of common NAT combinations connect directly, with no traffic through the server. The admin "matchmaking log" shows which endpoint each pair used.

### 2. Relay fallback - only when needed, never decrypted

- **Four-tier connectivity**: direct > designated client relay > ★ server relay > global default server relay, falling back in order.
- **Blind forwarding**: the server only forwards `LYR` / `LYF` ciphertext envelopes; end-to-end X25519 + AES-256-GCM stays between the peers, so relays and the admin UI never see plaintext.
- **Cut off immediately**: switching a relay back to "Direct" bumps RelayEpoch and makes the server drop leftover relay packets at once - no heartbeat or cache-expiry wait.
- **Same-segment only**: relay authorization checks both sides' `segment_id`, so cross-segment nodes cannot bypass isolation via a relay.

### 3. Multiple heartbeat servers + 255 isolated segments - any topology

- **Concurrent links**: one client can connect to several heartbeat servers at once; each link = one server + one segment + its own TUN / UDP / identity, fully independent.
- **255 /16 segments**: a single server can host `10.0.0.0/16` through `10.254.0.0/16` - 255 segments, 65,534 usable IPs each, about 16.71 million clients in total.
- **Join by name**: every segment has a unique join name; no name, no entry.
- **Isolated end to end**: heartbeat delivery, punch matchmaking, relay authorization and packet forwarding all filter on `segment_id` - cross-segment nodes are invisible and cannot ping each other.
- **Bulk operations**: migrate in bulk while keeping IP suffixes, bulk delete, restore deleted clients, bulk-remove denied entries.

---


## Key Features

- **Direct-first** — by default pure P2P; the server only handles registration, heartbeat, address exchange, punch signaling and relay configuration delivery.
- **Four connectivity modes** — direct > client relay > server relay > default server relay fallback. A client relay is another node; a server relay is the server blindly forwarding envelopes. End-to-end encryption holds for both.
- **Cut off immediately** — switching a relay back to "Direct" makes the server drop leftover relay packets at once, with no heartbeat or cache-expiry delay.
- **Real virtual adapter** — Wintun on Windows, kernel TUN on Linux. Just `ping 10.88.x.y`, `ssh`, or browse `http://10.88.x.y:port`; no SOCKS5 proxy or port mapping needed.
- **Self-hosted server supported** — use the author's public heartbeat server out of the box (only a server address is required and the network secret is fetched automatically), or deploy your own private server as described in section 3.
- **End-to-end encryption** — X25519 static keypair, HKDF-SHA256 session keys, AES-256-GCM packet authentication; optional full-encryption mode.
- **Automatic NAT hole-punching** — LAN addresses preferred for peers behind the same NAT, reflexive addresses for the rest; keepalives and automatic re-punching.
- **Web admin UI** (self-hosted server) — rename nodes, change IPs, release leases, disable/delete nodes and select relays; metadata only, cannot decrypt traffic.
- **Cross-platform** — Linux (amd64 / arm64), Windows (headless Go build).
- **Single-binary deployment** — no third-party runtime dependencies.
- **Process watchdog** — the Windows one-click package registers boot autostart plus a watchdog task every 5 minutes, so an unexpectedly exited process is restarted automatically; on Linux, systemd's `Restart=always` handles it.

---

## Web Admin Console Screenshots

A self-hosted server includes a Web admin console (by default `http://SERVER_IP:19999`) for visual node management, relay policies, segment isolation, server migration and bulk client updates. The console reads/writes node metadata only and **cannot decrypt any traffic**. Click an image to enlarge.

<table>
<tr>
<td align="center" width="50%"><b>Node Overview</b><br><a href="screenshots/console-nodes.png"><img src="screenshots/console-nodes.png" width="430" alt="Node overview"></a><br>Status · virtual IP · platform / version · public address · relay column</td>
<td align="center" width="50%"><b>Relay Policy</b><br><a href="screenshots/console-relay.png"><img src="screenshots/console-relay.png" width="430" alt="Relay settings"></a><br>Direct / follow default / server relay / specific node + mutual-relay and no-relay switches</td>
</tr>
<tr>
<td align="center"><b>Punch Matchmaking Log</b><br><a href="screenshots/console-punch.png"><img src="screenshots/console-punch.png" width="430" alt="Punch matchmaking log"></a><br>Hole-punching candidates and matchmaking steps in real time</td>
<td align="center"><b>Segment Management</b><br><a href="screenshots/console-segments.png"><img src="screenshots/console-segments.png" width="430" alt="Segment management"></a><br>Create / rename / set default · custom segment ID 0–254</td>
</tr>
<tr>
<td align="center"><b>Server Migration</b><br><a href="screenshots/console-migrate.png"><img src="screenshots/console-migrate.png" width="430" alt="Server migration"></a><br>Re-auth to push a new address · clients rebuild links automatically</td>
<td align="center"><b>Bulk Client Update</b><br><a href="screenshots/console-update.png"><img src="screenshots/console-update.png" width="430" alt="Client update"></a><br>Upload package · select nodes · targeted rollout</td>
</tr>
<tr>
<td align="center" colspan="2"><b>Secure Login</b><br><a href="screenshots/console-login.png"><img src="screenshots/console-login.png" width="430" alt="Secure login"></a><br>Local-only listener · create the admin account on first run · 24-hour session</td>
</tr>
</table>

---

## 1. Quick Start: Self-Hosted Server Supported

**The author's heartbeat server is used by default, ready out of the box.** You don't need to buy a server, file ICP filings, or open any inbound ports. The author's public heartbeat server only helps you and your peers **find each other** (route / address discovery); the actual data travels directly between your machines. For a fully private network, deploy your own server as described in section 3.

### 1. Join the network

Install the client on every machine (both Windows and Linux are covered in this section):

2. Right-click `install.bat` → **Run as administrator**;
3. The server address `47.108.48.69:7788` is built in. The script automatically fetches the network secret, writes the config, creates a `lynet` virtual adapter (Wintun), assigns a `10.88.x.y` address, and registers a boot-time autostart task.

> Want a different server? Edit one line at the top of `install.bat`:
> ```bat
> set "SERVER=47.108.48.69:7788"
> ```

### 2. Verify

```powershell
lynet ip        # local virtual IP, e.g. 10.88.0.5
lynet peers     # peer list: virtual IP / platform / direct / RTT
ping 10.88.0.6  # a peer's virtual IP
```

When the "direct" column reads "yes", the P2P tunnel is up. From then on `ssh root@10.88.0.6` or `http://10.88.0.6:8080` works exactly like a LAN.

### 3. Notes about the public heartbeat server

- Default subnet is `10.88.0.0/16`; a new node gets a **randomly assigned** virtual IP, packed per /24: `10.88.0.x` fills up first, then `10.88.1.x`. Leases are **no longer permanent** — deleting a node releases its IP immediately, and nodes offline for more than 7 days are reclaimed automatically (`lease_ttl_hours` is configurable). The IP is still kept across reconnects. Use the web admin's "Release IP" or "Change IP" to reassign;
- `open_join` is enabled on the server — anyone who knows the address can `GET /api/join` and obtain the secret. **This means all nodes on the same heartbeat server can see and reach each other.** If you run sensitive services, restrict sources with your OS firewall;
- The server sees node metadata (name, virtual IP, public endpoint) but **never sees or carries your application traffic**;
- For a fully private network (own subnet, own secret, own admin panel), host your own server as described in section 3.

---

## 2. Client Installation (Windows / Linux)

### Windows clients

One preconfigured build is included; **it only needs the SERVER line in `install.bat` changed, then double-click to install**:

| Directory | Build | Autostart | UI |
| --- | --- | --- | --- |
| `client/windows-go-headless/` | Go, headless (recommended for fleet deployment) | SYSTEM scheduled task at boot (session 0) | No window, no tray |

It will:
- fetch the network secret from `http://<SERVER>/api/join` automatically (pass `-Secret` in `install.ps1` if `open_join` is disabled);
- use the computer name as the node name, create a `lynet` Wintun adapter (MTU 1400);
- allow the program / UDP 7789 / ICMP inbound, and mark the adapter as a private network;
- register a SYSTEM scheduled task with automatic restart on failure.

**Install**: right-click `install.bat` → Run as administrator.
**Uninstall**: right-click `uninstall.bat` → Run as administrator. Config and node identity under `C:\ProgramData\lynet` are kept by default (identity survives reinstall). For a complete cleanup:

```powershell
powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig
```

**Common commands** (the install directory is added to the system PATH):

```powershell
lynet status     # local virtual IP, server connectivity, online peers
lynet peers      # peer list and direct-connect status
lynet ip         # print only the virtual IP
lynet restart    # restart the client
```

> Note: the uninstaller intentionally leaves the Wintun adapter `lynet` in place (to avoid removing another client's adapter). Remove it manually in Device Manager if needed.

### Linux client

`client/linux/` ships amd64 / arm64 binaries using the kernel TUN device and a systemd service for boot autostart:

```bash
cd client/linux
sudo bash install.sh client -s 47.108.48.69:7788   # author's heartbeat server by default; secret fetched automatically
# self-hosted server with open_join disabled:
sudo bash install.sh client -s <your-server-ip> -k <secret>
```

The script creates the kernel TUN adapter `lynet`, assigns a `10.88.x.y` address, installs the `lynet` systemd service and tunes UDP buffers. Check with `lynet status` / `lynet peers` / `lynet ip`; remove with `sudo bash uninstall.sh`.

> Replace the `-s` value with `your-public-ip:7788` to switch to your private network.

---

## 3. Self-Hosting the Server (Optional)

For a fully private network, install the signaling server on a Linux box with a public IP:

```bash
# amd64 / arm64 binaries are in server/linux/
cd server/linux
sudo bash install.sh server
```

The installer:
- generates a random network secret (or use `-k <secret>`), stored in `/etc/lynet/server.json`;
- registers the `lynet-server` systemd service (boot autostart, auto-restart);
- tunes UDP buffers via `/etc/sysctl.d/99-lynet.conf`;
- opens **7788 TCP + UDP** (registration / heartbeat / punch signaling) and **19999 TCP** (web admin);
- uses subnet `10.88.0.0/16` by default.

At the end it prints the network secret and `http://<public-ip>:19999`. **Create the admin account on first visit.**

### Server management

```bash
lynet-server status      # status + online peers
lynet-server nodes       # node table
lynet-server restart     # restart
lynet-server logs 100    # last 100 log lines
lynet-server version
```

The web panel can rename nodes, change IPs, disable/delete nodes, and supports **multi-select batch IP release** right in the node table (hot-applied within 10 seconds). IPs are assigned randomly within packed /24 blocks; leases are no longer permanent — deleting a node frees the address, and nodes offline for over 7 days are cleaned up together with their leases. It **only exposes metadata and cannot decrypt any traffic**; even with a server relay, the server just forwards envelopes without decrypting.

### Relay and bidirectional matchmaking

The **Relay** column in the node table offers four connectivity modes, applied in priority order:

1. **Direct (default)** — the server only exchanges addresses and punch signaling. Both sides punch simultaneously (ICE-style prflx endpoint feedback + ±64 port prediction + IPv6 auxiliary channel); the "matchmaking log" shows which endpoint each pair used and in which round it connected.
2. **Client relay** — pick an online node to forward for a target. Typical case: A↔B and B↔C work but A↔C does not; the return path is learned automatically. The relay node must reach both ends and both nodes must run **v1.0.18 or newer**.
3. **★ Server relay** — for symmetric NAT / CGNAT pairs with no usable client relay. The server blindly forwards `LYR`/`LYF` envelopes; end-to-end AES-256-GCM is preserved.
4. **Default server relay** — a global switch that falls back to the server when direct fails and no explicit relay is set.

Switching a relay back to "Direct" makes the server **immediately** drop leftover relay packets (v2.0.5+), with no heartbeat or cache-expiry delay.

### Pointing clients at your server

For Windows clients, change `SERVER` in `install.bat` to `your-public-ip:7788`. If you disabled `open_join` (add `"open_join": false` to `/etc/lynet/server.json`), also pass `-Secret <your-secret>` in `install.ps1`.

Linux client (in `client/linux/`):

```bash
cd client/linux
sudo bash install.sh client -s <your-server-ip>        # only the address is needed
sudo bash install.sh client -s <ip> -k <secret>        # when open_join is off
```

---

## 4. How It Works

1. **Registration** — the client registers with the network secret and receives a virtual IP; identity is an X25519 static keypair in `identity.json`.
2. **Heartbeat** — the client periodically syncs the peer list and candidate addresses; the server records each node's public `IP:port` (NAT mapping).
3. **Hole-punching** — both sides send encrypted punch packets to each other's candidates; a decryptable reply confirms a direct link, followed by periodic keepalives.
4. **Relay fallback** — if punching fails, traffic uses the configured client or server relay (`lynet peers` shows the relay); with no relay configured, peers stay disconnected. The server never decrypts.
5. **Data plane** — kernel TUN (Linux) / Wintun (Windows) exchanges raw IP packets; headers carry magic / version / type / node IDs / nonce.
6. **Encryption** — session key = X25519(local private, peer public) → HKDF-SHA256; full AES-256-GCM by default; `raw_mode` / `fast_mode` trade encryption for lower CPU (see section 5).

## 5. Defaults and Performance

| Item | Default | Notes |
| --- | --- | --- |
| Subnet | `10.88.0.0/16` | Must not overlap existing networks |
| MTU | `1400` | Keep both ends equal; do not exceed 1420 on plain 1500 Ethernet |
| Node port | `7788` | TCP registration/heartbeat + UDP punch signaling, same port |
| Client listen | `7789` | UDP |
| Web admin | `19999` | Self-hosted server only |
| UDP buffers | 16 MiB | sysctl tuning applied by the installer |
| `raw_mode` | `true` | Cleartext header after negotiation, lowest CPU; `false` restores full encryption |
| `fast_mode` | `true` | Payload unencrypted, header authenticated only; falls back with older peers |
| `blocked_ports` | `[9993]` | Prevents traffic loops with other networking tools |

> If another network also uses `10.88.x`, change `cidr` in the server's `server.json` (e.g. `10.99.0.0/16`) and restart.

## 6. FAQ

**Q: Can I use it without a public IP / behind NAT?**
Yes — that's the design goal. Clients connect out to the heartbeat server and punch through to peers; no inbound port needs to be opened.

**Q: Can the server see my traffic or act as a jump host?**
It cannot see plaintext. By default the server only handles registration, heartbeat and address exchange; if the admin explicitly selects a server relay, the server only forwards encrypted envelopes and cannot decrypt. Failed punching with no relay means no connection.

**Q: `lynet peers` always says "no"?**
Symmetric NAT on both ends (some 4G/5G or corporate egress) cannot be punched — an inherent limit of pure P2P. For peers behind the same NAT, check whether your router supports NAT hairpinning.

**Q: I get an IP but can't ping peers?**
Check the OS firewall allows ICMP and the `lynet` adapter. The Windows installer handles this, but a brand-new adapter may be classified as "Public" — change it to "Private".

**Q: Does it conflict with ZeroTier / Tailscale?**
No — lynet uses its own virtual adapter. Only subnet overlap is a risk; see section 5.

**Q: What happens if the heartbeat server goes down?**
Existing direct links keep working (data never traverses the server). Nodes re-register automatically once it recovers.

## 7. Repository Layout

```
github_release/
├── README.md / README_EN.md / README_RU.md / README_JA.md / README_FR.md
├── COMPARISON.md / COMPARISON_EN.md / COMPARISON_RU.md   # comparison with similar tools
├── source/                         # full source (Go, server IP stripped)
├── server/linux/                   # self-hosted server (optional)
│   ├── lynet-server-linux-amd64
│   ├── lynet-server-linux-arm64
│   ├── install.sh
│   └── uninstall.sh
└── client/
    ├── linux/                      # Linux client (amd64 / arm64 + install scripts)
    └── windows-go-headless/        # headless Go client (SERVER preconfigured)
```

## 8. License and Disclaimer

Provided "as is", without warranty of any kind. Users should evaluate suitability for their own network environment and comply with local laws. The author's public heartbeat server is a convenience service with no guarantee of availability, stability or security; self-hosting is recommended for production.

---

**Project**: lynet Virtual LAN — Site-to-Site Networking · **GitHub**: yztcsn
