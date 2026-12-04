# lynet Virtual LAN — Site-to-Site Networking

> Self-hosted server supported (or use the author's heartbeat server out of the box). No relay by default (a peer relay can be selected manually in the admin page). No port forwarding. Install the client and machines can `ping` / `ssh` / reach any port as if they were in the same rack.
>
> 中文: [README.md](README.md) · Русский: [README_RU.md](README_RU.md)

| Comparison with | 中文 | English | Русский |
| --- | --- | --- | --- |
| Tailscale / ZeroTier / WireGuard / EasyTier | [查看](COMPARISON.md) | [View](COMPARISON_EN.md) | [Смотреть](COMPARISON_RU.md) |

> ## 🆕 What's new in v1.0.19: manually select a peer relay in the admin page
>
> The default is still pure P2P. When two machines cannot establish a direct connection, the administrator can now **manually assign another node as a relay** for one of them in the Web admin page. If A↔B and B↔C work but A↔C does not, set C's relay to B and A→C traffic flows through B. Relaying happens only between nodes; the server still never forwards data.
>
> - **Relay selector**: the node table has a new "Relay" column; pick a relay node per target or keep "Direct". It is used only while the target has no confirmed bidirectional direct path, and direct is resumed automatically once available.
> - **Automatic reverse route**: the target learns the return route from forwarded packets, so replies use the same relay; learned routes expire after 5 minutes of inactivity. Relays must run v1.0.18+; older clients do not understand relay packets.
> - **v1.0.19 fix**: admin auto-refresh no longer resets dropdowns/buttons you are operating, and keeps the scroll position.
> - **Carried over** from earlier releases: ICE-style peer-reflexive endpoint reporting, ±64 port prediction, directed bidirectional hole-punching, persistent token + public-key reclaim, IPv6 auxiliary direct channel, global rendezvous slots, Web admin rename fix and one-click offline host cleanup.
>
> Download: `client/` (Windows C++ / Go-headless, Linux), `installers/` (one-click packages), `lynet-android-v1.0.19.apk` (signed). See the [Release notes](https://github.com/yztcsn/lynet/releases/tag/v1.0.19).

lynet is a **pure peer-to-peer virtual LAN** tool. It uses a TUN virtual adapter to place machines in one subnet (`10.88.0.0/16`), and peers establish direct UDP connections. Traffic **never passes through a server**.

The public server is only a **signaling / heartbeat server**: node registration, virtual IP allocation, address exchange, NAT hole-punching and relay configuration delivery. It contains **no data-forwarding code path** — even a fully compromised server cannot see or relay your traffic. If hole-punching fails, peers stay disconnected by default; the administrator may **manually assign a peer relay** in the Web admin page. Data flows only between nodes, never through the server, and there is no automatic relay fallback.

## Key Features

- **Pure P2P, zero server-side relay** — the server only handles registration, heartbeat, address exchange, punch signaling and relay configuration delivery.
- **Optional manual relay** — select a relay node for a target in the admin page; it is used only when no direct path exists, and the server never touches the traffic.
- **Real virtual adapter** — Wintun on Windows, kernel TUN on Linux. Just `ping 10.88.x.y`, `ssh`, or browse `http://10.88.x.y:port`; no SOCKS5 proxy or port mapping needed.
- **Self-hosted server supported** — use the author's public heartbeat server out of the box (only a server address is required and the network secret is fetched automatically), or deploy your own private server as described in section 3.
- **End-to-end encryption** — X25519 static keypair, HKDF-SHA256 session keys, AES-256-GCM packet authentication; optional full-encryption mode.
- **Automatic NAT hole-punching** — LAN addresses preferred for peers behind the same NAT, reflexive addresses for the rest; keepalives and automatic re-punching.
- **Web admin UI** (self-hosted server) — rename nodes, change IPs, multi-select batch-release leases, disable/delete nodes; metadata only, no traffic capability.
- **Cross-platform** — Linux (amd64 / arm64), Windows (C++ build / headless Go build).
- **Single-binary deployment** — no third-party runtime dependencies.

---

## 1. Quick Start: Self-Hosted Server Supported

**The author's heartbeat server is used by default, ready out of the box.** You don't need to buy a server, file ICP filings, or open any inbound ports. The author's public heartbeat server only helps you and your peers **find each other** (route / address discovery); the actual data travels directly between your machines. For a fully private network, deploy your own server as described in section 3.

### 1. Join the network

Install the client on every machine (both Windows and Linux are covered in this section):

1. Grab the whole `client/windows-go-headless/` (headless), `client/windows-cpp/` (C++) or `client/linux/` (Linux) directory from this repository;
2. Right-click `install.bat` → **Run as administrator**;
3. The server address `YOUR_SERVER_IP:7788` is built in. The script automatically fetches the network secret, writes the config, creates a `lynet` virtual adapter (Wintun), assigns a `10.88.x.y` address, and registers a boot-time autostart task.

> Want a different server? Edit one line at the top of `install.bat`:
> ```bat
> set "SERVER=YOUR_SERVER_IP:7788"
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

Two preconfigured builds are included; **both only need the SERVER line in `install.bat` changed, then double-click to install**:

| Directory | Build | Autostart | UI |
| --- | --- | --- | --- |
| `client/windows-go-headless/` | Go, headless (recommended for fleet deployment) | SYSTEM scheduled task at boot (session 0) | No window, no tray |
| `client/windows-cpp/` | C++, lower CPU usage | SYSTEM scheduled task at boot | No tray |

Both will:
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
sudo bash install.sh client -s YOUR_SERVER_IP:7788   # author's heartbeat server by default; secret fetched automatically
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

The web panel can rename nodes, change IPs, disable/delete nodes, and supports **multi-select batch IP release** right in the node table (hot-applied within 10 seconds). IPs are assigned randomly within packed /24 blocks; leases are no longer permanent — deleting a node frees the address, and nodes offline for over 7 days are cleaned up together with their leases. It **only exposes metadata and has no traffic-forwarding capability**.

### Selecting a manual peer relay

Use the **Relay** column in the node table to choose a relay node for a target (or keep "Direct"). Typical case: A↔B and B↔C work but A↔C does not — set C's relay to B, and A→C traffic is forwarded by B with the return path learned automatically. The setting is delivered on the next heartbeat (about 10 seconds).

Both the source and the relay node must run **v1.0.18 or newer**; older clients ignore relay packets. The relay node must be able to reach both ends. The server only delivers the configuration and never forwards traffic.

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
4. **No relay** — if punching fails, peers stay disconnected (`lynet peers` shows "no"). There is no forwarding path in the server.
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
No. There is no forwarding path in the server code; it only handles registration, heartbeat and address exchange. Failed punching means no connection.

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
├── README.md / README_EN.md / README_RU.md
├── COMPARISON.md / COMPARISON_EN.md / COMPARISON_RU.md   # comparison with similar tools
├── source/                         # full source (C++ / Go, public server IP removed)
├── server/linux/                   # self-hosted server (optional)
│   ├── lynet-server-linux-amd64
│   ├── lynet-server-linux-arm64
│   ├── install.sh
│   └── uninstall.sh
└── client/
    ├── linux/                      # Linux client (amd64 / arm64 + install scripts)
    ├── windows-cpp/                # C++ client (SERVER preconfigured)
    └── windows-go-headless/        # headless Go client (SERVER preconfigured)
```

## 8. License and Disclaimer

Provided "as is", without warranty of any kind. Users should evaluate suitability for their own network environment and comply with local laws. The author's public heartbeat server is a convenience service with no guarantee of availability, stability or security; self-hosting is recommended for production.

---

**Project**: lynet Virtual LAN — Site-to-Site Networking · **GitHub**: yztcsn
