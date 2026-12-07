package com.lynet.android;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.net.VpnService;
import android.os.Build;
import android.os.IBinder;
import android.os.ParcelFileDescriptor;
import android.util.Log;

import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.net.DatagramPacket;
import java.net.DatagramSocket;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.NetworkInterface;
import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.Enumeration;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;

/** Lynet VPN service: establishes a TUN interface and runs the P2P data plane. */
public class LynetVpnService extends VpnService {
    private static final String TAG = "LynetVPN";
    public static final String ACTION_START = "com.lynet.android.START";
    public static final String ACTION_STOP = "com.lynet.android.STOP";
    public static final String EXTRA_SERVER = "server";
    public static final String EXTRA_NAME = "name";
    public static final String EXTRA_SECRET = "secret";

    private static final int NOTIFICATION_ID = 1001;
    private static final String CHANNEL_ID = "lynet-vpn";
    private static final String DEFAULT_CIDR = "10.88.0.0/16";
    private static final long PRFLX_TTL_MS = 120000L;
    private static final int MAX_PRFLX_PER_PEER = 8;
    private static final long CONFIRMED_RX_TIMEOUT_MS = 12000L;
    private static final long RELAY_ROUTE_TTL_MS = 300000L;

    private final AtomicBoolean running = new AtomicBoolean(false);
    // START/STOP 走同一条串行队列，避免 connect 与 shutdown 交错执行。
    private final ExecutorService ops = Executors.newSingleThreadExecutor(r -> {
        Thread t = new Thread(r, "lynet-ops");
        t.setDaemon(true);
        return t;
    });
    private final AtomicBoolean shuttingDown = new AtomicBoolean(false);
    private volatile boolean stopRequested;
    private volatile boolean foregroundStarted;
    private volatile Thread connectThread;
    private volatile Thread tunThread, udpThread, syncThread, punchThread, regThread;
    private ParcelFileDescriptor tunFd;
    private DatagramSocket udp;
    private FileInputStream tunIn;
    private FileOutputStream tunOut;
    private volatile byte[] myId, myPriv, myPub;
    private volatile String myIdHex, myPubB64, token, myIp, cidr, serverUdpStr;
    private volatile String serverHost, currentServer;
    private volatile int serverPort = 7788, localPort;
    private volatile Api api;
    private volatile int syncFails = 0;
    private volatile long lastDiscoveryAt = 0;
    private volatile String lastError;
    private final Map<String, Peer> peers = Collections.synchronizedMap(new LinkedHashMap<>());
    // Server-suggested directed punch tasks (mutually unreachable peers), plus the
    // last slot executed, so each rendezvous slot fires only once.
    private volatile List<Api.PunchHint> punchHints = new ArrayList<>();
    // Administrator-configured relay routes: target node ID -> relay node ID.
    private volatile Map<String, String> relayRoutes = new HashMap<>();
    // Server-computed mutual relay routes (target -> relay), obeyed even when
    // local relay_enabled is false, same as the desktop client.
    private volatile Map<String, String> autoRelayRoutes = new HashMap<>();
    // Server-side toggle: relay pairs with no direct path and no explicit relay.
    private volatile boolean defaultServerRelay = false;
    private volatile long lastDirectedAt = 0;
    // Server clock minus local clock (Unix seconds), measured from each sync's
    // "now". Rendezvous slots are absolute server timestamps; a skewed local
    // clock would otherwise miss the punch window entirely.
    private volatile long clockOffset = 0;
    private final AtomicReference<String> status = new AtomicReference<>("未连接");
    private final AtomicBoolean serverConnected = new AtomicBoolean(false);
    private volatile NetPrefix virtualNet = parseCidr(DEFAULT_CIDR);

    public static void start(Context ctx, String server, String name, String secret) {
        Intent i = new Intent(ctx, LynetVpnService.class);
        i.setAction(ACTION_START);
        i.putExtra(EXTRA_SERVER, server);
        i.putExtra(EXTRA_NAME, name);
        i.putExtra(EXTRA_SECRET, secret);
        ctx.startForegroundService(i);
    }

    public static void stop(Context ctx) {
        Intent i = new Intent(ctx, LynetVpnService.class);
        i.setAction(ACTION_STOP);
        ctx.startService(i);
    }

    public static String statusText() { return sInstance != null ? sInstance.status.get() : "未连接"; }
    public static String lastErrorText() { return sInstance != null ? sInstance.lastError : null; }
    public static boolean isRunning() { return sInstance != null && sInstance.running.get(); }
    public static String myIp() { return sInstance != null ? sInstance.myIp : null; }
    public static boolean serverOk() { return sInstance != null && sInstance.serverConnected.get(); }
    /** 返回带状态、中继机器与中继策略的节点行，供界面直接展示。 */
    /** 一条结构化的节点展示数据，供界面按行排版，避免长文本拼接换行错乱。 */
    public static final class PeerRow {
        public final String name, ip, state, relay, policy;
        public final boolean noRelay;
        PeerRow(String name, String ip, String state, String relay, String policy, boolean noRelay) {
            this.name = name;
            this.ip = ip;
            this.state = state;
            this.relay = relay;
            this.policy = policy;
            this.noRelay = noRelay;
        }
    }

    public static List<PeerRow> peerRows() {
        if (sInstance == null) return new ArrayList<>();
        List<PeerRow> out = new ArrayList<>();
        synchronized (sInstance.peers) {
            Map<String, String> names = new HashMap<>();
            for (Peer p : sInstance.peers.values()) names.put(p.id, p.name);
            for (Peer p : sInstance.peers.values()) {
                // 与实际发包路径使用同一个 relayFor：已选中继时不能再显示“直连”，
                // 否则会出现“直连 + 中继”自相矛盾的一行（桌面端 v2.0.4 同样修正）。
                String via = sInstance.relayFor(p);
                boolean relayed = via != null && !via.isEmpty();
                String state = (!relayed && p.active != null) ? "直连" : "非直连";
                String relay;
                if (!relayed) relay = "-";
                else if (Proto.SERVER_RELAY_ID.equals(via)) relay = "服务端";
                else {
                    String n = names.get(via);
                    relay = n == null || n.isEmpty() ? via.substring(0, Math.min(8, via.length())) : n;
                }
                String policy = p.relayPolicy == null || p.relayPolicy.isEmpty() ? "跟随默认" : p.relayPolicy;
                out.add(new PeerRow(p.name, p.ip, state, relay, policy, p.noRelay));
            }
        }
        return out;
    }

    public static List<String> peerList() {
        List<PeerRow> rows = peerRows();
        List<String> out = new ArrayList<>();
        for (PeerRow r : rows) {
            out.add(r.name + "  " + r.ip + "  [" + r.state + "]  中继:" + r.relay + "  策略:" + r.policy
                    + (r.noRelay ? "  (不当中继)" : ""));
        }
        return out;
    }
    private static volatile LynetVpnService sInstance;

    @Override public void onCreate() { super.onCreate(); sInstance = this; }
    @Override public IBinder onBind(Intent intent) { return null; }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent == null || ACTION_STOP.equals(intent.getAction())) {
            requestStop();
            return START_NOT_STICKY;
        }
        if (running.get()) return START_STICKY;
        // startForegroundService() 要求 5 秒内调用 startForeground()：此处同步发布"连接中"通知。
        showForeground("连接中…", "正在建立 lynet 连接");
        // 在主线程上、入队前重置取消标志，保证紧随其后的 STOP 不会被 connect 覆盖。
        stopRequested = false;
        shuttingDown.set(false);
        ops.execute(() -> connect(intent.getStringExtra(EXTRA_SERVER),
                intent.getStringExtra(EXTRA_NAME), intent.getStringExtra(EXTRA_SECRET)));
        return START_STICKY;
    }

    private void requestStop() {
        stopRequested = true;
        ops.execute(this::shutdown);
    }

    private void connect(String server, String name, String secret) {
        connectThread = Thread.currentThread();
        running.set(true);
        lastError = null;
        try {
            checkCancelled();
            status.set("正在连接服务器…");
            // Resolve server host:port
            String s = server.trim().replaceFirst("^https?://", "");
            int colon = s.lastIndexOf(':');
            if (colon > 0) {
                serverHost = s.substring(0, colon);
                serverPort = Integer.parseInt(s.substring(colon + 1));
            } else {
                serverHost = s;
                serverPort = 7788;
            }
            currentServer = serverHost + ":" + serverPort;
            checkCancelled();
            final String effectiveSecret;
            if (secret == null || secret.isEmpty()) {
                status.set("正在向服务器领取网络密钥…");
                Api.JoinInfo join = Api.join(server);
                if (join.secret == null || join.secret.isEmpty()) throw new Exception("服务器未开放自动加入，请在设置中填写网络密钥");
                effectiveSecret = join.secret;
            } else {
                effectiveSecret = secret;
            }

            checkCancelled();
            Prefs prefs = new Prefs(this);
            Prefs.Identity ident = prefs.identity();
            myId = ident.id;
            myPriv = ident.priv;
            myPub = ident.pub;
            myIdHex = ident.idHex;
            myPubB64 = ident.pubB64;
            if (name == null || name.isEmpty()) name = android.os.Build.MODEL;

            checkCancelled();
            // Bind UDP socket. protect() keeps it out of the VPN tunnel (critical).
            udp = new DatagramSocket(0);
            udp.setSoTimeout(1500);
            if (!protect(udp)) throw new Exception("无法保护 UDP socket 免于 VPN 环路");
            localPort = udp.getLocalPort();

            checkCancelled();
            api = new Api(currentServer, effectiveSecret, prefs);
            final String finalName = name;
            Api.RegisterReq rr = new Api.RegisterReq();
            rr.id = myIdHex; rr.name = name; rr.platform = "android/" + Build.VERSION.RELEASE;
            rr.pubkey = myPubB64; rr.udpPort = localPort;
            Api.RegisterResp reg;
            try {
                reg = api.register(rr);
            } catch (Exception registerError) {
                // The configured server may be gone. Ask the public discovery
                // page once and rebuild registration there before giving up.
                if (!maybeDiscoverServer(true)) throw registerError;
                reg = new Api.RegisterResp(token, myIp, cidr, serverUdpStr, "", 0L);
                if (reg.token == null || reg.token.isEmpty()) throw registerError;
            }
            checkCancelled();
            token = reg.token;
            serverUdpStr = reg.serverUdp;
            applyNet(reg.ip, reg.cidr);

            checkCancelled();
            // 使用服务端下发的网段，不再硬编码 10.88/16。
            NetPrefix np = virtualNet;
            Builder b = new Builder();
            b.setSession("lynet");
            b.setMtu(1400);
            b.addAddress(myIp, np.prefix);
            b.addRoute(intToIp(np.network), np.prefix);
            // No DNS override: split tunnel must not affect the device's normal browsing.
            tunFd = b.establish();
            if (tunFd == null) throw new Exception("建立 VPN 接口失败（用户可能取消了授权）");
            tunIn = new FileInputStream(tunFd.getFileDescriptor());
            tunOut = new FileOutputStream(tunFd.getFileDescriptor());

            checkCancelled();
            // 用同一个通知 ID 把"连接中"更新为"已连接"。
            showForeground("已连接 · " + myIp, name);
            serverConnected.set(true);
            status.set("已连接 · " + myIp);

            // Start data-plane threads.
            tunThread = new Thread(this::tunLoop, "lynet-tun");
            udpThread = new Thread(this::udpLoop, "lynet-udp");
            syncThread = new Thread(() -> syncLoop(finalName), "lynet-sync");
            punchThread = new Thread(this::punchLoop, "lynet-punch");
            regThread = new Thread(this::regLoop, "lynet-reg");
            tunThread.start(); udpThread.start(); syncThread.start(); punchThread.start(); regThread.start();

            checkCancelled();
            doSync(finalName);
        } catch (CancelledException e) {
            status.set("未连接");
        } catch (Exception e) {
            Log.e(TAG, "connect failed", e);
            // 失败原因保留到 lastError，shutdown 不会清除，UI 可展示。
            lastError = e.getMessage() != null ? e.getMessage() : e.toString();
            status.set("连接失败: " + lastError);
            shutdown();
        } finally {
            connectThread = null;
        }
    }

    private void checkCancelled() throws CancelledException {
        if (stopRequested || Thread.currentThread().isInterrupted()) throw new CancelledException();
    }

    private static final class CancelledException extends Exception {
        private static final long serialVersionUID = 1L;
    }

    private void applyNet(String ip, String c) {
        if (ip != null && !ip.isEmpty()) myIp = ip;
        if (c != null && !c.isEmpty()) {
            cidr = c;
            NetPrefix np = parseCidr(c);
            if (np != null) virtualNet = np;
        }
    }

    private void showForeground(String title, String text) {
        NotificationManager nm = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        if (nm == null) return;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            nm.createNotificationChannel(new NotificationChannel(CHANNEL_ID, "lynet VPN", NotificationManager.IMPORTANCE_LOW));
        }
        Intent ni = new Intent(this, MainActivity.class);
        PendingIntent pi = PendingIntent.getActivity(this, 0, ni,
                PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        Notification.Builder nb = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                ? new Notification.Builder(this, CHANNEL_ID)
                : new Notification.Builder(this);
        nb.setSmallIcon(R.drawable.ic_stat_vpn)
                .setContentTitle(title)
                .setContentText(text)
                .setContentIntent(pi)
                .setOngoing(true);
        Notification n = nb.build();
        if (!foregroundStarted) {
            startForeground(NOTIFICATION_ID, n);
            foregroundStarted = true;
        } else {
            nm.notify(NOTIFICATION_ID, n);
        }
    }

    /** 解析服务端下发的 CIDR（如 10.88.0.0/16），返回掩码后的网络地址与前缀长度。 */
    private static NetPrefix parseCidr(String c) {
        if (c == null) return null;
        String[] p = c.trim().split("/", 2);
        if (p.length != 2) return null;
        int v = ipToInt(p[0]);
        if (v < 0) return null;
        try {
            int bits = Integer.parseInt(p[1].trim());
            if (bits < 0 || bits > 32) return null;
            int mask = bits == 0 ? 0 : (0xFFFFFFFF << (32 - bits));
            return new NetPrefix(v & mask, bits);
        } catch (NumberFormatException e) {
            return null;
        }
    }

    private static int ipToInt(String ip) {
        if (ip == null) return -1;
        String[] o = ip.trim().split("\\.");
        if (o.length != 4) return -1;
        try {
            int v = 0;
            for (String s : o) {
                int x = Integer.parseInt(s.trim());
                if (x < 0 || x > 255) return -1;
                v = (v << 8) | x;
            }
            return v;
        } catch (NumberFormatException e) {
            return -1;
        }
    }

    private static String intToIp(int v) {
        return ((v >>> 24) & 0xff) + "." + ((v >>> 16) & 0xff) + "." + ((v >>> 8) & 0xff) + "." + (v & 0xff);
    }

    private static final class NetPrefix {
        final int network;
        final int prefix;
        NetPrefix(int network, int prefix) { this.network = network; this.prefix = prefix; }
    }

    // ---------------- TUN -> UDP ----------------
    private void tunLoop() {
        byte[] buf = new byte[20000];
        while (running.get() && tunFd != null) {
            try {
                int n = tunIn.read(buf);
                if (n <= 0) continue;
                handleTunPacket(buf, n);
            } catch (Exception e) {
                if (running.get()) Log.e(TAG, "tun read", e);
                if (!running.get()) break;
            }
        }
    }

    private void handleTunPacket(byte[] buf, int n) {
        // IPv4 only; destination address at bytes 16..19 of the IP header.
        if (n < 20 || (buf[0] & 0xf0) != 0x40) return;
        int ihl = (buf[0] & 0x0f) * 4;
        if (ihl < 20 || n < ihl) return;
        String dst = (buf[16] & 0xff) + "." + (buf[17] & 0xff) + "." + (buf[18] & 0xff) + "." + (buf[19] & 0xff);
        Peer p;
        synchronized (peers) {
            p = null;
            for (Peer q : peers.values()) if (q.ip.equals(dst)) { p = q; break; }
        }
        if (p == null) return;
        byte[] inner = new byte[n + 1];
        inner[0] = Proto.INNER_IP;
        System.arraycopy(buf, 0, inner, 1, n);
        sendInner(p, Proto.TYPE_DATA, inner);
    }

    /** Apply administrator-configured relays to real data frames only. */
    private void sendInner(Peer p, byte type, byte[] inner) {
        if (type == Proto.TYPE_DATA && inner.length > 0
                && (inner[0] == Proto.INNER_IP || inner[0] == Proto.INNER_STREAM)) {
            String via = relayFor(p);
            if (Proto.SERVER_RELAY_ID.equals(via)) {
                sendToServerRelay(p, inner);
                return;
            }
            if (via != null) {
                Peer rp;
                synchronized (peers) { rp = peers.get(via); }
                if (rp != null && rp != p) {
                    sendInnerDirect(rp, Proto.TYPE_DATA, Proto.encodeRelayRequest(p.idBytes, myId, inner));
                    return;
                }
            }
        }
        sendInnerDirect(p, type, inner);
    }

    /** Seal a frame for the target end-to-end and send it via the server relay. */
    private void sendToServerRelay(Peer p, byte[] inner) {
        if (serverUdpStr == null || token == null || token.isEmpty() || p.session == null) return;
        try {
            // Standard full-encryption frame (never fast/raw) for interoperability.
            byte[] frame = p.session.seal(Proto.TYPE_DATA, myId, p.idBytes, inner);
            byte[] tk = token.getBytes("UTF-8");
            if (tk.length > 255) tk = java.util.Arrays.copyOf(tk, 255);
            byte[] env = new byte[Proto.RELAY_UP_HEAD + tk.length + frame.length];
            env[0] = Proto.RELAY_UP0; env[1] = Proto.RELAY_UP1; env[2] = Proto.RELAY_UP2; env[3] = Proto.RELAY_ENV_VER;
            System.arraycopy(p.idBytes, 0, env, 4, 8);
            System.arraycopy(myId, 0, env, 12, 8);
            env[20] = (byte) tk.length;
            System.arraycopy(tk, 0, env, 21, tk.length);
            System.arraycopy(frame, 0, env, 21 + tk.length, frame.length);
            InetSocketAddress sa = parseAddrPort(serverUdpStr);
            udpSend(env, sa);
        } catch (Exception e) {
            Log.d(TAG, "sendToServerRelay " + p.name + ": " + e.getMessage());
        }
    }

    /** 返回服务端配置的中继（不判断是否已直连），仅供界面展示。 */
    private String configuredRelay(Peer p) {
        String via = relayRoutes.get(p.id);
        if (validRelay(via)) return via;
        via = autoRelayRoutes.get(p.id);
        if (validRelay(via)) return via;
        if (p.relayVia != null && validRelay(p.relayVia)
                && (System.currentTimeMillis() - p.relayViaAt) < RELAY_ROUTE_TTL_MS) return p.relayVia;
        if (defaultServerRelay) return Proto.SERVER_RELAY_ID;
        return null;
    }

    private boolean validRelay(String via) {
        return via != null && !via.isEmpty() && !via.equals(myIdHex);
    }

    /** Return the relay for p, or null when a confirmed direct path should win. */
    private String relayFor(Peer p) {
        long now = System.currentTimeMillis();
        // 管理页显式「直连（拒绝中继）」优先级最高，任何中继都不得生效。
        if ("直连（拒绝中继）".equals(p.relayPolicy)) return null;
        if (p.active != null && p.confirmedRx > 0
                && (now - p.confirmedRx) < CONFIRMED_RX_TIMEOUT_MS) return null;
        String via = relayRoutes.get(p.id);
        if (via != null && !via.equals(p.id) && !via.equals(myIdHex)) return via;
        // 相互中继由服务端按 RTT 计算，即使本地 relay_enabled=false 也必须遵守。
        via = autoRelayRoutes.get(p.id);
        if (via != null && !via.equals(p.id) && !via.equals(myIdHex)) return via;
        if (p.relayVia != null && !p.relayVia.equals(p.id) && !p.relayVia.equals(myIdHex)
                && (now - p.relayViaAt) < RELAY_ROUTE_TTL_MS) return p.relayVia;
        if (defaultServerRelay) return Proto.SERVER_RELAY_ID;
        return null;
    }

    private void sendInnerDirect(Peer p, byte type, byte[] inner) {
        Proto.Session s = p.session;
        if (s == null) return;
        try {
            byte[] pkt = sealFor(p, type, inner);
            InetSocketAddress active = p.active;
            if (active != null) {
                udpSend(pkt, active);
            } else {
                synchronized (p.candidates) {
                    for (InetSocketAddress c : p.candidates) udpSend(pkt, c);
                }
            }
        } catch (Exception e) {
            Log.d(TAG, "sendInner " + p.name + ": " + e.getMessage());
        }
    }

    /** 向指定来源地址回包（PONG 必须回源，而不是走 active/candidates）。 */
    private void sendInnerTo(Peer p, byte type, byte[] inner, InetSocketAddress dst) {
        if (p == null || p.session == null || dst == null) return;
        try {
            udpSend(sealFor(p, type, inner), dst);
        } catch (Exception e) {
            Log.d(TAG, "sendInnerTo " + p.name + ": " + e.getMessage());
        }
    }

    private byte[] sealFor(Peer p, byte type, byte[] inner) throws GeneralSecurityException {
        Proto.Session s = p.session;
        if (s == null) throw new GeneralSecurityException("no session");
        if (p.rawOk && "1".equals(prefRaw())) return s.sealRaw(myId, p.idBytes, inner);
        if (p.fastOk && type == Proto.TYPE_DATA && inner.length > 20 && inner[0] == Proto.INNER_IP) {
            return s.sealFast(myId, p.idBytes, inner);
        }
        return s.seal(type, myId, p.idBytes, inner);
    }

    private String prefRaw() { return "1"; }

    private void udpSend(byte[] pkt, InetSocketAddress dst) {
        if (dst == null) return;
        try {
            udp.send(new DatagramPacket(pkt, pkt.length, dst));
        } catch (Exception ignored) {}
    }

    // ---------------- UDP -> TUN ----------------
    private void udpLoop() {
        byte[] buf = new byte[65536];
        while (running.get() && udp != null) {
            try {
                DatagramPacket dp = new DatagramPacket(buf, buf.length);
                udp.receive(dp);
                byte[] pkt = Arrays.copyOfRange(dp.getData(), dp.getOffset(), dp.getOffset() + dp.getLength());
                if (pkt.length < 4) continue;
                if (pkt[0] == 'L' && pkt[1] == 'Y' && pkt[2] == 'S') {
                    // Server registration ack carrying observed public address.
                    continue;
                }
                if (pkt[0] == Proto.RELAY_DOWN0 && pkt[1] == Proto.RELAY_DOWN1 &&
                        pkt[2] == Proto.RELAY_DOWN2 && pkt[3] == Proto.RELAY_ENV_VER &&
                        pkt.length > Proto.RELAY_DOWN_HEAD) {
                    // Downstream server relay: decrypt with origin's session, learn
                    // reverse route, dispatch data; no direct-path bookkeeping.
                    handleServerRelayFrame(pkt);
                    continue;
                }
                InetSocketAddress src = (InetSocketAddress) dp.getSocketAddress();
                handlePeerPacket(pkt, src);
            } catch (java.net.SocketTimeoutException ex) {
                // expected, allows checking running flag
            } catch (Exception e) {
                if (running.get()) Log.d(TAG, "udp receive", e);
            }
        }
    }

    /** Process a downstream frame delivered by the server (never decrypted there). */
    private void handleServerRelayFrame(byte[] pkt) {
        byte[] origin = Arrays.copyOfRange(pkt, 4, 12);
        if (Arrays.equals(origin, myId)) return;
        String id = Proto.hex(origin);
        Peer p;
        synchronized (peers) { p = peers.get(id); }
        if (p == null) return;
        if (p.session == null) {
            synchronized (p) {
                if (p.session == null) {
                    try { p.session = new Proto.Session(myPriv, p.pub, myId, p.idBytes); }
                    catch (Exception e) { return; }
                }
            }
        }
        byte[] frame = Arrays.copyOfRange(pkt, Proto.RELAY_DOWN_HEAD, pkt.length);
        byte[] inner;
        try { inner = p.session.open(frame); }
        catch (Exception e) { return; }
        p.relayVia = Proto.SERVER_RELAY_ID;
        p.relayViaAt = System.currentTimeMillis();
        if (inner.length > 0) handleInnerPayload(p, inner, null);
    }

    private void handlePeerPacket(byte[] pkt, InetSocketAddress addr) {
        // Ignore packets sourced from the virtual subnet (tunnel loop prevention).
        String srcIp = addr.getAddress() != null ? addr.getAddress().getHostAddress() : "";
        if (isVirtualIp(srcIp)) return;

        byte[] sid = Proto.senderId(pkt);
        Peer p = null;
        if (sid != null) {
            String id = Proto.hex(sid);
            synchronized (peers) { p = peers.get(id); }
        }
        if (p == null) {
            // Fast packets hide the sender ID: try each session's mask.
            synchronized (peers) {
                for (Peer q : peers.values()) {
                    Proto.Session s = q.session;
                    if (s == null) continue;
                    byte[] h = s.unmaskHeader(pkt);
                    if (h.length >= 20 && h[0] == Proto.MAGIC0 && h[1] == Proto.MAGIC1
                            && h[2] == Proto.VERSION && h[3] == Proto.TYPE_FAST) { p = q; break; }
                }
            }
        }
        if (p == null) return;
        if (p.session == null) {
            synchronized (p) {
                if (p.session == null) {
                    try { p.session = new Proto.Session(myPriv, p.pub, myId, p.idBytes); }
                    catch (Exception e) { return; }
                }
            }
        }
        byte[] inner;
        try { inner = p.session.open(pkt); }
        catch (Exception e) { return; }
        notePrflx(p, addr);

        boolean isKeep = inner.length > 0 && inner[0] == Proto.INNER_KEEP;
        boolean isPong = inner.length > 0 && inner[0] == Proto.INNER_PONG;
        boolean isPing = inner.length > 0 && inner[0] == Proto.INNER_PING;
        boolean isCtl = isKeep || isPing; // PUNCH/KEEP/PING do not own 'active'

        // Update candidate/path. Only real data or PONG may switch active.
        synchronized (p) {
            if (!isCtl || isPong) p.confirmedRx = System.currentTimeMillis();
            if (isCtl) addCandidate(p, addr);
            if (p.active == null && (!isCtl || isPong)) {
                p.active = addr;
                p.activeSeen = System.currentTimeMillis();
            } else if (p.active != null && addr.equals(p.active) && !isCtl) {
                p.activeSeen = System.currentTimeMillis();
            } else if (p.active != null && isPong) {
                p.active = addr;
                p.activeSeen = System.currentTimeMillis();
            } else if (p.active != null && System.currentTimeMillis() - p.activeSeen > 3000) {
                p.active = addr;
                p.activeSeen = System.currentTimeMillis();
            }
            p.lastRecv = System.currentTimeMillis();
        }

        if (inner.length == 0) return;
        if (inner[0] == Proto.INNER_RELAY) {
            handleRelay(p, inner, addr);
            return;
        }
        handleInnerPayload(p, inner, addr);
    }

    /** Forward relay requests and learn reverse routes from forwarded frames. */
    private void handleRelay(Peer p, byte[] inner, InetSocketAddress addr) {
        Proto.RelayEnvelope env = Proto.decodeRelay(inner);
        if (env == null || env.payload.length == 0 || env.payload[0] == Proto.INNER_RELAY) return;
        if (env.mode == Proto.RELAY_REQUEST) {
            // The origin must match the session-authenticated outer sender.
            if (!Arrays.equals(env.origin, p.idBytes)) return;
            if (Arrays.equals(env.target, myId)) {
                handleInnerPayload(p, env.payload, addr);
                return;
            }
            Peer tp;
            synchronized (peers) { tp = peers.get(Proto.hex(env.target)); }
            if (tp == null || tp == p) return;
            sendInnerDirect(tp, Proto.TYPE_DATA, Proto.encodeRelayForward(env.origin, env.payload));
            return;
        }
        if (env.mode == Proto.RELAY_FORWARD) {
            if (Arrays.equals(env.origin, myId) || Arrays.equals(env.origin, p.idBytes)) return;
            Peer op;
            synchronized (peers) {
                op = peers.get(Proto.hex(env.origin));
                if (op != null) {
                    op.relayVia = p.id;
                    op.relayViaAt = System.currentTimeMillis();
                }
            }
            handleInnerPayload(op != null ? op : p, env.payload, addr);
        }
    }

    private void handleInnerPayload(Peer p, byte[] inner, InetSocketAddress addr) {
        switch (inner[0]) {
            case Proto.INNER_IP:
                try {
                    if (tunOut != null) tunOut.write(inner, 1, inner.length - 1);
                } catch (Exception ignored) {}
                break;
            case Proto.INNER_PING:
                if (inner.length >= 9) {
                    byte[] reply = new byte[9];
                    reply[0] = Proto.INNER_PONG;
                    System.arraycopy(inner, 1, reply, 1, 8);
                    // PONG 直接回源地址，避免走 active/candidates 选错路径。
                    sendInnerTo(p, Proto.TYPE_DATA, reply, addr);
                }
                break;
            case Proto.INNER_PONG:
                if (inner.length >= 9) {
                    long ts = Proto.getU64(inner, 1);
                    // PING 时间戳为 Unix epoch 毫秒 * 1e6，必须与这里保持一致。
                    if (ts > 0) p.rttMs = System.currentTimeMillis() - ts / 1000000L;
                }
                break;
            case Proto.INNER_KEEP:
                boolean fast = false, raw = false;
                for (String s : Proto.decodeKeep(Arrays.copyOfRange(inner, 1, inner.length))) {
                    if (Proto.KEEP_FAST_TOKEN.equals(s)) { fast = true; continue; }
                    if (Proto.KEEP_RAW_TOKEN.equals(s)) { raw = true; continue; }
                    InetSocketAddress ap = parseAddrPort(s);
                    if (ap != null) addCandidate(p, ap);
                }
                if (fast) p.fastOk = true;
                if (raw) p.rawOk = true;
                break;
        }
    }

    private void addCandidate(Peer p, InetSocketAddress ap) {
        if (ap == null || ap.getAddress() == null) return;
        String ip = ap.getAddress().getHostAddress();
        if (isVirtualIp(ip) || isOverlayIp(ip)) return;
        synchronized (p.candidates) {
            p.candidates.remove(ap);
            p.candidates.add(ap);
            while (p.candidates.size() > 16) p.candidates.remove(0);
        }
    }

    // notePrflx records the source endpoint of an authenticated inbound packet.
    // The server returns it as a fresh punch candidate for this peer.
    private void notePrflx(Peer p, InetSocketAddress addr) {
        if (addr == null || addr.getAddress() == null || addr.getPort() == 0) return;
        String ip = addr.getAddress().getHostAddress();
        if (isVirtualIp(ip) || isOverlayIp(ip)) return;
        String endpoint = ip + ":" + addr.getPort();
        long now = System.currentTimeMillis();
        synchronized (p.prflx) {
            p.prflx.entrySet().removeIf(e -> now - e.getValue() > PRFLX_TTL_MS);
            p.prflx.put(endpoint, now);
            while (p.prflx.size() > MAX_PRFLX_PER_PEER) {
                String oldest = null;
                long oldestAt = Long.MAX_VALUE;
                for (Map.Entry<String, Long> e : p.prflx.entrySet()) {
                    if (e.getValue() < oldestAt) {
                        oldestAt = e.getValue();
                        oldest = e.getKey();
                    }
                }
                if (oldest == null) break;
                p.prflx.remove(oldest);
            }
        }
    }

    private void fillPrflxReports(Api.SyncReq req) {
        long now = System.currentTimeMillis();
        synchronized (peers) {
            for (Peer p : peers.values()) {
                synchronized (p.prflx) {
                    for (Map.Entry<String, Long> e : p.prflx.entrySet()) {
                        if (now - e.getValue() <= PRFLX_TTL_MS) req.prflx.add(p.id + "=" + e.getKey());
                    }
                }
            }
        }
    }

    // Third-party overlay/container networks (ZeroTier/Docker/WSL) are only
    // reachable inside their own tunnel. Using them as punch candidates creates
    // a tunnel-inside-tunnel loop: fake "direct" links, exploding packet counts.
    private boolean isOverlayIp(String ip) {
        int v = ipToInt(ip);
        if (v < 0) return false;
        // 172.16.0.0/12
        if ((v & 0xFFF00000) == (0xAC100000 & 0xFFF00000)) return true;
        // 10.147.0.0/16 and 10.242.0.0/16 (ZeroTier defaults)
        if ((v & 0xFFFF0000) == (0x0A930000 & 0xFFFF0000)) return true;
        if ((v & 0xFFFF0000) == (0x0AF20000 & 0xFFFF0000)) return true;
        return false;
    }

    /** 与 addAddress/addRoute 使用同一份服务端下发前缀判断虚拟地址。 */
    private boolean isVirtualIp(String ip) {
        NetPrefix np = virtualNet;
        if (np == null) return false;
        int v = ipToInt(ip);
        if (v < 0) return false;
        int mask = np.prefix == 0 ? 0 : (0xFFFFFFFF << (32 - np.prefix));
        return (v & mask) == np.network;
    }

    private InetSocketAddress parseAddrPort(String s) {
        try {
            int i = s.lastIndexOf(':');
            if (i <= 0) return null;
            String h = s.substring(0, i);
            if (h.startsWith("[")) h = h.substring(1, h.length() - 1);
            return new InetSocketAddress(InetAddress.getByName(h), Integer.parseInt(s.substring(i + 1)));
        } catch (Exception e) { return null; }
    }

    // ---------------- Server registration (UDP) ----------------
    private void regLoop() {
        while (running.get()) {
            sendServerReg();
            try { Thread.sleep(15000); } catch (InterruptedException e) { return; }
        }
    }

    private void sendServerReg() {
        if (token == null || serverUdpStr == null || myId == null) return;
        InetSocketAddress sa = parseAddrPort(serverUdpStr);
        if (sa == null) return;
        byte[] tok = token.getBytes(StandardCharsets.UTF_8);
        byte[] pkt = new byte[12 + tok.length];
        pkt[0] = 'L'; pkt[1] = 'Y'; pkt[2] = 'S'; pkt[3] = 1;
        System.arraycopy(myId, 0, pkt, 4, 8);
        System.arraycopy(tok, 0, pkt, 12, tok.length);
        udpSend(pkt, sa);
    }

    // ---------------- Sync ----------------
    /** Move to another heartbeat server and rebuild registration from scratch. */
    private boolean applyMigration(String target, long seq) {
        String norm = Api.normalizeServer(target);
        if (norm == null || norm.isEmpty() || norm.equals(currentServer)) return false;
        Prefs prefs = new Prefs(this);
        if (seq > 0 && seq <= prefs.migrationSeq() && norm.equals(prefs.migrationTarget())) return false;
        try {
            status.set("正在迁移心跳服务器…");
            Api.JoinInfo join = Api.join(norm);
            if (join.secret == null || join.secret.isEmpty()) throw new Exception("新服务器未开放自动加入");
            prefs.server(norm);
            prefs.put("secret", join.secret);
            prefs.token("");
            prefs.migrationTarget(norm);
            if (seq > prefs.migrationSeq()) prefs.migrationSeq(seq);
            int c = norm.lastIndexOf(':');
            serverHost = norm.substring(0, c);
            serverPort = Integer.parseInt(norm.substring(c + 1));
            currentServer = norm;
            token = "";
            serverUdpStr = null;
            serverConnected.set(false);
            synchronized (peers) { peers.clear(); }
            punchHints = new ArrayList<>();
            relayRoutes = new HashMap<>();
            autoRelayRoutes = new HashMap<>();
            clockOffset = 0;
            api = new Api(norm, join.secret, prefs);

            Api.RegisterReq rr = new Api.RegisterReq();
            rr.id = myIdHex; rr.name = prefs.name().isEmpty() ? android.os.Build.MODEL : prefs.name();
            rr.platform = "android"; rr.pubkey = myPubB64; rr.udpPort = localPort;
            Api.RegisterResp reg = api.register(rr);
            token = reg.token;
            serverUdpStr = reg.serverUdp;
            applyNet(reg.ip, reg.cidr);
            Log.i(TAG, "migrated heartbeat server to " + norm);
            return true;
        } catch (Exception e) {
            Log.e(TAG, "heartbeat migration failed", e);
            lastError = e.getMessage();
            return false;
        }
    }

    /** Fetch the heartbeat server from the public fallback page. */
    private boolean maybeDiscoverServer(boolean force) {
        long now = System.currentTimeMillis();
        if (!force && lastDiscoveryAt > 0 && now - lastDiscoveryAt < 300000) return false;
        lastDiscoveryAt = now;
        String addr = Api.discoverServer();
        if (addr == null || addr.isEmpty()) {
            Log.d(TAG, "discovery page did not return a server");
            return false;
        }
        String norm = Api.normalizeServer(addr);
        if (norm == null || norm.equals(currentServer)) return false;
        return applyMigration(norm, 0);
    }

    private void syncLoop(String name) {
        while (running.get()) {
            try { Thread.sleep(10000); }
            catch (InterruptedException e) { return; }
            if (!running.get()) break;
            try {
                doSync(name);
                syncFails = 0;
            } catch (Exception e) {
                syncFails++;
                Log.d(TAG, "sync: " + e.getMessage());
                status.set("同步失败: " + e.getMessage());
                if (syncFails >= 3) maybeDiscoverServer(false);
                // Token may be invalid: re-register once.
                try {
                    Api.RegisterReq rr = new Api.RegisterReq();
                    rr.id = myIdHex; rr.name = name; rr.platform = "android";
                    rr.pubkey = myPubB64; rr.udpPort = localPort;
                    Api.RegisterResp reg = api.register(rr);
                    token = reg.token; serverUdpStr = reg.serverUdp; applyNet(reg.ip, reg.cidr);
                } catch (Exception ignored) {}
            }
        }
    }

    private void doSync(String name) throws Exception {
        Api.SyncReq req = new Api.SyncReq();
        req.id = myIdHex; req.token = token; req.name = name; req.pubkey = myPubB64; req.udpPort = localPort; req.version = BuildConfig.VERSION_NAME;
        req.localEndpoints.addAll(localEndpoints());
        // Report online-but-not-direct peers so the server can pair both sides
        // into the same rendezvous slot.
        synchronized (peers) {
            long now = System.currentTimeMillis();
            for (Peer p : peers.values()) {
                boolean confirmedDirect = p.active != null && p.confirmedRx > 0
                        && (now - p.confirmedRx) < CONFIRMED_RX_TIMEOUT_MS;
                if (p.online && !confirmedDirect) req.unconnected.add(p.id);
            }
        }
        fillPrflxReports(req);
        Api.SyncResp resp = api.sync(req);
        if (resp.migrationServer != null && !resp.migrationServer.isEmpty()
                && applyMigration(resp.migrationServer, resp.migrationSeq)) {
            return;
        }
        applyNet(resp.ip, resp.cidr);
        if (resp.serverUdp != null && !resp.serverUdp.isEmpty()) serverUdpStr = resp.serverUdp;
        if (resp.now > 0) clockOffset = resp.now - (System.currentTimeMillis() / 1000L);
        punchHints = resp.punchHints;
        relayRoutes = resp.relays;
        autoRelayRoutes = resp.autoRelays;
        defaultServerRelay = resp.defaultServerRelay;
        serverConnected.set(true);
        synchronized (peers) {
            for (Api.PeerInfo pi : resp.peers) {
                if (pi.id.equals(myIdHex)) continue;
                Peer p = peers.get(pi.id);
                if (p == null) {
                    p = new Peer();
                    p.id = pi.id;
                    p.idBytes = Proto.unhex(pi.id);
                    p.pub = android.util.Base64.decode(pi.pubkey, android.util.Base64.DEFAULT);
                    peers.put(pi.id, p);
                }
                p.name = pi.name;
                p.ip = pi.ip;
                p.online = pi.online;
                p.relayPolicy = pi.relayPolicy;
                p.noRelay = pi.noRelay;
                synchronized (p) {
                    try { p.session = new Proto.Session(myPriv, p.pub, myId, p.idBytes); }
                    catch (Exception ignored) {}
                }
                for (String e : pi.endpoints) {
                    InetSocketAddress ap = parseAddrPort(e);
                    if (ap != null) addCandidate(p, ap);
                }
            }
            // Remove peers no longer present.
            peers.keySet().removeIf(id -> {
                for (Api.PeerInfo pi : resp.peers) if (pi.id.equals(id)) return false;
                return true;
            });
        }
        status.set("已连接 · " + myIp + " · " + peers.size() + " 个节点");
    }

    private List<String> localEndpoints() {
        List<String> out = new ArrayList<>();
        try {
            Enumeration<NetworkInterface> ifaces = NetworkInterface.getNetworkInterfaces();
            while (ifaces.hasMoreElements()) {
                NetworkInterface ni = ifaces.nextElement();
                if (!ni.isUp() || ni.isLoopback() || ni.isVirtual()) continue;
                Enumeration<InetAddress> addrs = ni.getInetAddresses();
                while (addrs.hasMoreElements()) {
                    InetAddress a = addrs.nextElement();
                    if (a instanceof java.net.Inet4Address && !a.isLoopbackAddress() && !a.isLinkLocalAddress()) {
                        String ip = a.getHostAddress();
                        if (!isVirtualIp(ip)) out.add(ip + ":" + localPort);
                    }
                }
            }
        } catch (Exception ignored) {}
        return out;
    }

    /** Keep payload endpoints: real local addresses plus capability tokens. */
    private List<String> keepEndpoints() {
        List<String> out = localEndpoints();
        out.add(Proto.KEEP_FAST_TOKEN);
        out.add(Proto.KEEP_RAW_TOKEN);
        return out;
    }

    // ---------------- Punch ----------------
    private void punchLoop() {
        int fast = 0;
        while (running.get()) {
            try { Thread.sleep(fast < 8 ? 500 : 6000); }
            catch (InterruptedException e) { return; }
            if (!running.get()) break;
            sendDirected();
            punchAll();
            if (fast < 8) fast++;
        }
    }

    // Send directed punch packets at the server-suggested rendezvous slot, using
    // the freshly observed public endpoints (not stale/filtered local candidates).
    // Both peers receive hints pointing at each other and fire in the same slot.
    private void sendDirected() {
        List<Api.PunchHint> hints = punchHints;
        if (hints == null || hints.isEmpty()) return;
        long nowSec = System.currentTimeMillis() / 1000L + clockOffset;
        long at = 0;
        for (Api.PunchHint h : hints) if (h.at > at) at = h.at;
        if (at == 0 || nowSec < at - 4 || nowSec > at + 6 || lastDirectedAt == at) return;
        lastDirectedAt = at;

        List<String> eps = keepEndpoints();
        byte[] keep = Proto.encodeKeep(eps);
        byte[] keepInner = new byte[keep.length + 1];
        keepInner[0] = Proto.INNER_KEEP;
        System.arraycopy(keep, 0, keepInner, 1, keep.length);
        byte[] ping = new byte[9];
        ping[0] = Proto.INNER_PING;
        byte[] ts = Proto.putU64(System.currentTimeMillis() * 1_000_000L);
        System.arraycopy(ts, 0, ping, 1, 8);

        for (Api.PunchHint h : hints) {
            if (h.at != at) continue;
            Peer p;
            synchronized (peers) { p = peers.get(h.targetId); }
            if (p == null || p.session == null) continue;
            boolean connected = p.active != null && (System.currentTimeMillis() - p.activeSeen) < 12000;
            if (connected) continue;
            List<InetSocketAddress> targets = new ArrayList<>();
            for (String e : h.endpoints) {
                InetSocketAddress ap = parseAddrPort(e);
                if (ap == null || isVirtualIp(ap.getAddress().getHostAddress())
                        || isOverlayIp(ap.getAddress().getHostAddress())) continue;
                targets.add(ap);
            }
            if (targets.isEmpty()) continue;
            try {
                byte[] pkt = sealFor(p, Proto.TYPE_PUNCH, keepInner);
                byte[] px = sealFor(p, Proto.TYPE_DATA, ping);
                for (int round = 0; round < 15; round++) {
                    for (InetSocketAddress ap : targets) {
                        udpSend(pkt, ap);
                        udpSend(px, ap);
                    }
                    try { Thread.sleep(200); } catch (InterruptedException e) { return; }
                }
            } catch (Exception ignored) {}
        }
    }

    private void punchAll() {
        List<String> eps = keepEndpoints();
        byte[] keep = Proto.encodeKeep(eps);
        long now = System.currentTimeMillis();
        List<Peer> snapshot;
        synchronized (peers) { snapshot = new ArrayList<>(peers.values()); }
        for (Peer p : snapshot) {
            if (p.session == null) continue;
            byte[] keepInner = new byte[keep.length + 1];
            keepInner[0] = Proto.INNER_KEEP;
            System.arraycopy(keep, 0, keepInner, 1, keep.length);
            boolean connected = p.active != null && (now - p.activeSeen) < 12000;
            byte type = connected ? Proto.TYPE_DATA : Proto.TYPE_PUNCH;
            try {
                byte[] pkt = sealFor(p, type, keepInner);
                if (connected) {
                    udpSend(pkt, p.active);
                } else {
                    synchronized (p.candidates) {
                        for (InetSocketAddress c : p.candidates) udpSend(pkt, c);
                    }
                }
            } catch (Exception ignored) {}

            // PING for RTT and bidirectional path discovery.
            // PONG 侧按 epoch 毫秒计算 RTT，这里必须用同一时间基准。
            byte[] ping = new byte[9];
            ping[0] = Proto.INNER_PING;
            byte[] ts = Proto.putU64(System.currentTimeMillis() * 1_000_000L);
            System.arraycopy(ts, 0, ping, 1, 8);
            try {
                byte[] px = sealFor(p, Proto.TYPE_DATA, ping);
                if (connected) {
                    if (p.active != null) udpSend(px, p.active);
                } else {
                    synchronized (p.candidates) {
                        for (InetSocketAddress c : p.candidates) udpSend(px, c);
                    }
                }
            } catch (Exception ignored) {}
        }
    }

    private void shutdown() {
        if (!shuttingDown.compareAndSet(false, true)) return;
        stopRequested = true;
        running.set(false);
        serverConnected.set(false);
        // 不清除 lastError：失败原因需要保留给 UI 展示。
        if (lastError == null) status.set("未连接");

        // 先中断并限时 join 各工作线程，再置空引用、关闭 fd/socket。
        interruptAndJoin(connectThread); connectThread = null;
        interruptAndJoin(tunThread); tunThread = null;
        interruptAndJoin(udpThread); udpThread = null;
        interruptAndJoin(syncThread); syncThread = null;
        interruptAndJoin(punchThread); punchThread = null;
        interruptAndJoin(regThread); regThread = null;

        FileInputStream in = tunIn; tunIn = null;
        FileOutputStream out = tunOut; tunOut = null;
        DatagramSocket sock = udp; udp = null;
        ParcelFileDescriptor fd = tunFd; tunFd = null;
        closeQuietly(in); closeQuietly(out); closeQuietly(sock); closeQuietly(fd);

        if (foregroundStarted) {
            stopForeground(true);
            foregroundStarted = false;
        }
        stopSelf();
    }

    private static void interruptAndJoin(Thread t) {
        if (t == null || t == Thread.currentThread()) return;
        t.interrupt();
        try { t.join(1000); }
        catch (InterruptedException e) { Thread.currentThread().interrupt(); }
    }

    private static void closeQuietly(java.io.Closeable c) {
        if (c == null) return;
        try { c.close(); } catch (Exception ignored) {}
    }

    @Override public void onDestroy() { shutdown(); super.onDestroy(); }

    private static final class Peer {
        String id;
        byte[] idBytes;
        byte[] pub;
        volatile Proto.Session session;
        volatile String name, ip;
        volatile boolean online;
        volatile boolean fastOk, rawOk;
        volatile InetSocketAddress active;
        volatile long activeSeen, lastRecv;
        volatile long confirmedRx;
        volatile long rttMs;
        final List<InetSocketAddress> candidates = new ArrayList<>();
        final Map<String, Long> prflx = new LinkedHashMap<>();
        volatile String relayVia;
        volatile long relayViaAt;
        volatile String relayPolicy = "";
        volatile boolean noRelay;
    }
}
