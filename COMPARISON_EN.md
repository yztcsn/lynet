# lynet vs. Similar Networking Tools

> Data cutoff: 2026-12-03, based on official websites and repositories. Plans and features change quickly — always check the vendor's site.
> Performance note: apart from lynet's own measurements, this comparison cites no cross-product benchmarks; numbers from different network environments are not directly comparable.

[简体中文](COMPARISON.md) · [Русский](COMPARISON_RU.md) · [Main README](README_EN.md)

## TL;DR

**lynet is a minimal, self-hostable, pure-P2P virtual adapter network**: the server only handles registration, heartbeat, address exchange and NAT-punch signaling, and **never forwards your application traffic**. If punching fails, there is no connection — there is no relay fallback. Tailscale and ZeroTier offer richer account systems and relay fallback; WireGuard is only the underlying protocol and you build the control plane; EasyTier is decentralized and can route through shared public nodes.

## At a glance

| Project | Architecture / control plane | Does server carry your data? | Encryption | Self-hosting | Platforms | Free tier / license | Best fit |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **lynet** | Central heartbeat server + P2P data plane; server only exchanges addresses and punch signaling | **No**. No tunnel means no connection — no relay fallback | Optional AES-GCM / fast mode; `raw_mode` carries cleartext (performance default) | Yes — Linux amd64/arm64 one-click packages | Linux, Windows (C++ / headless Go) | Source published; README says "as is", no explicit LICENSE file in repo | You want full control of the control plane, accept direct-only connectivity, and want one-click installers |
| **Tailscale** | Control plane + DERP signaling/relay, WireGuard data plane | Direct first; falls back to **DERP relay** when direct fails (traffic stays WireGuard-encrypted, DERP cannot decrypt it) | WireGuard end-to-end | Official service is SaaS; self-hosting the control plane usually means Headscale or similar | Windows/macOS/Linux/iOS/Android and more | Personal free (around 6 users); Standard ~$8/user/mo, Premium ~$18/user/mo | Accounts, ACLs, multi-cloud, mobile clients, relay fallback |
| **ZeroTier** | Global root servers + network controller, SD-WAN oriented | End-to-end encrypted; roots handle discovery and authorization | 256-bit end-to-end | Self-hosted roots supported (mostly enterprise / high-compliance) | Windows/macOS/Linux/iOS/Android and more | Personal free: 10 devices / 1 network, non-commercial; commercial per device | Multiple virtual networks, SD-WAN, mobile access |
| **WireGuard** | VPN protocol and kernel implementation only — **no control plane** | No central server; you configure endpoints yourself | WireGuard | No server required, but key distribution, endpoint discovery and NAT traversal are your job | Linux/Windows/macOS/Android/iOS | Kernel components GPLv2; others MIT / BSD / Apache 2.0 / GPL | Maximum performance and control, comfortable writing configs |
| **EasyTier** | Rust decentralized mesh VPN, shared public nodes available | P2P first; shared nodes can also relay | WireGuard; AES-GCM for relayed traffic | Yes — you can run your own public nodes | Windows/macOS/Linux/Android (iOS planned) | LGPL-3.0 (per official LICENSE) | No-public-IP networking, subnet proxy, WebSocket / QUIC links |

## The differences that matter

### 1. Does the server carry traffic?

- **lynet**: the server has no forwarding path at all. It tells you where your peers are; you build a direct UDP tunnel. Zero server bandwidth cost and a small privacy surface — but **symmetric NAT on both sides means no connection**, with no alternative path.
- **Tailscale**: tries direct first, then falls back to DERP. DERP only forwards already-encrypted WireGuard packets and cannot read them, but traffic still traverses a third-party server. Peer relays can also be set up.
- **ZeroTier**: global root servers handle discovery and authorization; data is end-to-end encrypted. Self-hosted roots exist mainly for enterprise / compliance deployments.
- **EasyTier**: shared public nodes can serve both discovery and relaying, so connectivity is easier when nobody has a public IP.

### 2. Encryption defaults differ

lynet supports AES-GCM and a fast mode, but when `raw_mode` is enabled and negotiated, the data plane is a **24-byte header plus cleartext payload** (the preconfigured packages in this repo enable raw by default for performance). If your link crosses untrusted networks, disable raw mode in `lynet.json` to enable encryption. Tailscale, ZeroTier, WireGuard and EasyTier all encrypt traffic by default.

### 3. Accounts, secrets and out-of-box setup

- lynet needs no account: the installer calls `GET /api/join` to fetch the network secret and subnet. The author's public heartbeat server has `open_join` enabled — **all nodes on that server can see and reach each other**. For isolation, host your own server and turn `open_join` off.
- Tailscale and ZeroTier have full account consoles, ACLs and device management, at the cost of an account dependency.
- WireGuard leaves key management entirely to you.

### 4. Platform coverage

lynet currently supports **Linux (amd64/arm64) and Windows (C++ / headless Go)** only — no macOS, Android or iOS client. For phones, Tailscale, ZeroTier, WireGuard or EasyTier (which can bridge mobile devices through a WireGuard portal) are better choices.

### 5. Operations and visibility

lynet ships a web admin panel (rename nodes, reassign virtual IPs, disable/delete nodes) and CLI commands `lynet status` / `lynet peers` / `lynet ip`; the admin panel likewise **has no traffic-forwarding capability**. Tailscale and ZeroTier consoles offer more (ACLs, audit logs, SSO), usually as part of paid tiers.

## Which one should I pick?

- **lynet**: a fleet of Linux/Windows machines, you want to own the server, direct-only connectivity is acceptable, and you want installers with the server address preconfigured.
- **Tailscale**: phones / macOS, ACLs, zero-config experience, or mandatory relay fallback.
- **ZeroTier**: multiple virtual networks, SD-WAN features, enterprise compliance.
- **WireGuard**: you only want the protocol, will script everything, and value a minimal attack surface with kernel-level performance.
- **EasyTier**: many nodes behind NAT, shared-node relaying, subnet proxy or multi-protocol links.

## Sources

- Tailscale pricing: https://tailscale.com/pricing
- Tailscale DERP (relay fallback and encryption): https://tailscale.com/kb/1232/derp
- ZeroTier pricing: https://zerotier.com/pricing
- WireGuard website (including license): https://www.wireguard.com/
- EasyTier official LICENSE (LGPL-3.0): https://github.com/EasyTier/EasyTier/blob/main/LICENSE

> This is a factual feature comparison, not an endorsement or a criticism of any project. Each project is provided under its own license and terms.
