package com.lynet.android;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import javax.net.ssl.HttpsURLConnection;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** HTTP client for lynet-server's /api/join, /api/register, /api/sync. */
final class Api {
    // 统一取自 build.gradle 的 versionName（当前为 1.0.5），与客户端其它端保持一致。
    private static final String CLIENT_VERSION = BuildConfig.VERSION_NAME;
    private final String base;
    private final String secret;
    private final Prefs prefs;
    // Re-registration of an existing ID must prove node ownership with its token.
    // Persisted in SharedPreferences so a restart never loses node ownership (403).
    private String token;

    Api(String server, String secret, Prefs prefs) {
        this.base = "http://" + normalizeServer(server);
        this.secret = secret;
        this.prefs = prefs;
        this.token = prefs != null ? prefs.get("token", "") : "";
    }

    private void saveToken(String value) {
        token = value;
        if (prefs != null) prefs.token(value);
    }

    static String normalizeServer(String s) {
        s = s.trim();
        if (s.contains("://")) s = s.replaceFirst("^https?://", "");
        if (!s.contains(":")) s += ":7788";
        return s;
    }

    /** GET /api/join: fetch network secret/cidr from server when open_join is enabled. */
    static JoinInfo join(String server) throws Exception {
        String url = "http://" + normalizeServer(server) + "/api/join";
        String body = http(url, "GET", null, null, null, 10000);
        JSONObject j = new JSONObject(body);
        return new JoinInfo(j.optString("secret"), j.optString("cidr"), j.optString("advertise"));
    }

    RegisterResp register(RegisterReq req) throws Exception {
        JSONObject j = new JSONObject();
        j.put("id", req.id);
        j.put("name", req.name);
        j.put("platform", req.platform);
        j.put("pubkey", req.pubkey);
        j.put("udp_port", req.udpPort);
        j.put("version", CLIENT_VERSION);
        String body;
        JSONObject r;
        try {
            body = http(base + "/api/register", "POST", j.toString(), secret, token, 12000);
            r = new JSONObject(body);
        } catch (Exception e) {
            // Server state may have been reset; clear the stale token and retry once.
            if (token.isEmpty()) throw e;
            saveToken("");
            body = http(base + "/api/register", "POST", j.toString(), secret, token, 12000);
            r = new JSONObject(body);
        }
        if (r.has("error") && !r.optString("error").isEmpty()) throw new Exception(r.getString("error"));
        saveToken(r.optString("token"));
        JSONObject mg = r.optJSONObject("migration");
        String mgServer = mg != null ? mg.optString("server", "") : "";
        long mgSeq = mg != null ? mg.optLong("seq", 0L) : 0L;
        return new RegisterResp(token, r.optString("ip"), r.optString("cidr"), r.optString("server_udp"), mgServer, mgSeq);
    }

    SyncResp sync(SyncReq req) throws Exception {
        JSONObject j = new JSONObject();
        j.put("id", req.id);
        j.put("token", req.token);
        j.put("name", req.name);
        j.put("platform", "android");
        j.put("pubkey", req.pubkey);
        j.put("udp_port", req.udpPort);
        if (req.version != null && !req.version.isEmpty()) j.put("version", req.version);
        JSONArray arr = new JSONArray();
        for (String e : req.localEndpoints) arr.put(e);
        j.put("local_endpoints", arr);
        JSONArray unc = new JSONArray();
        for (String id : req.unconnected) unc.put(id);
        j.put("unconnected", unc);
        JSONArray prflx = new JSONArray();
        for (String report : req.prflx) prflx.put(report);
        j.put("prflx", prflx);
        String body = http(base + "/api/sync", "POST", j.toString(), secret, token, 12000);
        JSONObject r = new JSONObject(body);
        if (r.has("error") && !r.optString("error").isEmpty()) throw new Exception(r.getString("error"));
        SyncResp out = new SyncResp();
        out.ip = r.optString("ip");
        out.cidr = r.optString("cidr");
        out.serverUdp = r.optString("server_udp");
        out.defaultServerRelay = r.optBoolean("default_server_relay", false);
        out.now = r.optLong("now", 0L);
        out.rendezvousAt = r.optLong("rendezvous_at", 0L);
        JSONObject mg = r.optJSONObject("migration");
        if (mg != null) {
            out.migrationServer = mg.optString("server", "");
            out.migrationSeq = mg.optLong("seq", 0L);
        }
        JSONObject relays = r.optJSONObject("relays");
        if (relays != null) {
            java.util.Iterator<String> keys = relays.keys();
            while (keys.hasNext()) {
                String key = keys.next();
                String value = relays.optString(key, "");
                if (!value.isEmpty()) out.relays.put(key, value);
            }
        }
        JSONObject auto = r.optJSONObject("auto_relays");
        if (auto != null) {
            java.util.Iterator<String> keys = auto.keys();
            while (keys.hasNext()) {
                String key = keys.next();
                String value = auto.optString(key, "");
                if (!value.isEmpty()) out.autoRelays.put(key, value);
            }
        }
        JSONArray peers = r.optJSONArray("peers");
        if (peers != null) {
            for (int i = 0; i < peers.length(); i++) {
                JSONObject p = peers.getJSONObject(i);
                PeerInfo pi = new PeerInfo();
                pi.id = p.optString("id");
                pi.name = p.optString("name");
                pi.ip = p.optString("ip");
                pi.pubkey = p.optString("pubkey");
                pi.online = p.optBoolean("online");
                pi.relayPolicy = p.optString("relay_policy", "");
                pi.noRelay = p.optBoolean("no_relay", false);
                JSONArray eps = p.optJSONArray("endpoints");
                if (eps != null) for (int k = 0; k < eps.length(); k++) pi.endpoints.add(eps.getString(k));
                out.peers.add(pi);
            }
        }
        // Server-suggested directed punch tasks for mutually-unreachable peers.
        JSONArray hints = r.optJSONArray("punch_hints");
        if (hints != null) {
            for (int i = 0; i < hints.length(); i++) {
                JSONObject h = hints.getJSONObject(i);
                PunchHint ph = new PunchHint();
                ph.targetId = h.optString("target_id");
                ph.at = h.optLong("at");
                JSONArray heps = h.optJSONArray("endpoints");
                if (heps != null) for (int k = 0; k < heps.length(); k++) ph.endpoints.add(heps.getString(k));
                out.punchHints.add(ph);
            }
        }
        return out;
    }

    /** Fetch the current heartbeat server from the public fallback page. */
    static String discoverServer() {
        HttpURLConnection conn = null;
        try {
            conn = (HttpsURLConnection) new URL("https://example.invalid/discovery1").openConnection();
            conn.setConnectTimeout(10000);
            conn.setReadTimeout(10000);
            int code = conn.getResponseCode();
            if (code != 200) return null;
            StringBuilder sb = new StringBuilder();
            try (BufferedReader br = new BufferedReader(new InputStreamReader(conn.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = br.readLine()) != null) {
                    sb.append(line);
                    if (sb.length() > 262144) break;
                }
            }
            return parseServer(sb.toString());
        } catch (Exception ignored) {
            return null;
        } finally {
            if (conn != null) conn.disconnect();
        }
    }

    static String parseServer(String body) {
        if (body == null) return null;
        Pattern quoted = Pattern.compile("\"(?:server|heartbeat|heartbeat_server|addr|address|endpoint)\"\\s*:\\s*\"([^\"]+)\"", Pattern.CASE_INSENSITIVE);
        Matcher m = quoted.matcher(body);
        if (m.find()) {
            String v = cleanServer(m.group(1));
            if (v != null) return v;
        }
        Pattern labeled = Pattern.compile("(?:server|heartbeat|heartbeat_server|addr|address|endpoint)\\s*[:=]\\s*([A-Za-z0-9][A-Za-z0-9.\\-]*)(?::(\\d{2,5}))?", Pattern.CASE_INSENSITIVE);
        m = labeled.matcher(body);
        while (m.find()) {
            String v = cleanServer(m.group(2) == null ? m.group(1) : m.group(1) + ":" + m.group(2));
            if (v != null && !v.equals("example.invalid:443")) return v;
        }
        Pattern hostPort = Pattern.compile("\\b((?:\\d{1,3}\\.){3}\\d{1,3}|(?:[A-Za-z0-9-]+\\.)+[A-Za-z]{2,}):(\\d{2,5})\\b");
        m = hostPort.matcher(body);
        while (m.find()) {
            String v = cleanServer(m.group(1) + ":" + m.group(2));
            if (v != null && !v.equals("example.invalid:443")) return v;
        }
        return null;
    }

    private static String cleanServer(String raw) {
        if (raw == null) return null;
        String s = raw.trim();
        if (s.contains("://")) s = s.replaceFirst("^https?://", "");
        if (s.endsWith("/")) s = s.substring(0, s.length() - 1);
        if (s.isEmpty() || s.contains("/") || s.contains(" ")) return null;
        String host = s, port = "7788";
        int c = s.lastIndexOf(':');
        if (c > 0) {
            host = s.substring(0, c);
            port = s.substring(c + 1);
        }
        try {
            int p = Integer.parseInt(port);
            if (p < 1 || p > 65535 || host.isEmpty()) return null;
        } catch (NumberFormatException ignored) {
            return null;
        }
        return host + ":" + port;
    }

    private static String http(String url, String method, String body, String secret, String token, int timeoutMs) throws Exception {
        HttpURLConnection conn = (HttpURLConnection) new URL(url).openConnection();
        try {
            conn.setRequestMethod(method);
            conn.setConnectTimeout(timeoutMs);
            conn.setReadTimeout(timeoutMs);
            conn.setDoInput(true);
            if ("POST".equals(method)) {
                conn.setDoOutput(true);
                conn.setRequestProperty("Content-Type", "application/json");
            }
            if (secret != null && !secret.isEmpty()) conn.setRequestProperty("X-Lynet-Secret", secret);
            if (token != null && !token.isEmpty()) conn.setRequestProperty("X-Lynet-Token", token);
            if (body != null) {
                byte[] b = body.getBytes(StandardCharsets.UTF_8);
                conn.setFixedLengthStreamingMode(b.length);
                try (OutputStream os = conn.getOutputStream()) {
                    os.write(b);
                }
            }
            int code = conn.getResponseCode();
            StringBuilder sb = new StringBuilder();
            java.io.InputStream is = code >= 400 ? conn.getErrorStream() : conn.getInputStream();
            if (is != null) {
                try (BufferedReader br = new BufferedReader(new InputStreamReader(is, StandardCharsets.UTF_8))) {
                    String line;
                    while ((line = br.readLine()) != null) sb.append(line);
                }
            }
            if (code != 200) throw new Exception("HTTP " + code + ": " + sb);
            return sb.toString();
        } finally {
            conn.disconnect();
        }
    }

    static final class JoinInfo {
        final String secret, cidr, advertise;
        JoinInfo(String secret, String cidr, String advertise) {
            this.secret = secret; this.cidr = cidr; this.advertise = advertise;
        }
    }
    static final class RegisterReq {
        String id, name, platform, pubkey; int udpPort;
    }
    static final class RegisterResp {
        final String token, ip, cidr, serverUdp, migrationServer;
        final long migrationSeq;
        RegisterResp(String token, String ip, String cidr, String serverUdp, String migrationServer, long migrationSeq) {
            this.token = token; this.ip = ip; this.cidr = cidr; this.serverUdp = serverUdp;
            this.migrationServer = migrationServer; this.migrationSeq = migrationSeq;
        }
    }
    static final class SyncReq {
        String id, token, name, pubkey, version; int udpPort;
        List<String> localEndpoints = new ArrayList<>();
        List<String> unconnected = new ArrayList<>();
        List<String> prflx = new ArrayList<>();
    }
    static final class SyncResp {
        String ip, cidr, serverUdp;
        long now, rendezvousAt, migrationSeq;
        String migrationServer = "";
        boolean defaultServerRelay = false;
        final List<PeerInfo> peers = new ArrayList<>();
        final List<PunchHint> punchHints = new ArrayList<>();
        final Map<String, String> relays = new HashMap<>();
        final Map<String, String> autoRelays = new HashMap<>();
    }
    static final class PeerInfo {
        String id, name, ip, pubkey, relayPolicy = "";
        boolean online, noRelay;
        final List<String> endpoints = new ArrayList<>();
    }
    static final class PunchHint {
        String targetId;
        long at;
        final List<String> endpoints = new ArrayList<>();
    }
}
