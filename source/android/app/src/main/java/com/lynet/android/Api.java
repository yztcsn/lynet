package com.lynet.android;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;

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

    private static String normalizeServer(String s) {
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
        return new RegisterResp(token, r.optString("ip"), r.optString("cidr"), r.optString("server_udp"));
    }

    SyncResp sync(SyncReq req) throws Exception {
        JSONObject j = new JSONObject();
        j.put("id", req.id);
        j.put("token", req.token);
        j.put("name", req.name);
        j.put("platform", "android");
        j.put("pubkey", req.pubkey);
        j.put("udp_port", req.udpPort);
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
        out.now = r.optLong("now", 0L);
        out.rendezvousAt = r.optLong("rendezvous_at", 0L);
        JSONObject relays = r.optJSONObject("relays");
        if (relays != null) {
            java.util.Iterator<String> keys = relays.keys();
            while (keys.hasNext()) {
                String key = keys.next();
                String value = relays.optString(key, "");
                if (!value.isEmpty()) out.relays.put(key, value);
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
        final String token, ip, cidr, serverUdp;
        RegisterResp(String token, String ip, String cidr, String serverUdp) {
            this.token = token; this.ip = ip; this.cidr = cidr; this.serverUdp = serverUdp;
        }
    }
    static final class SyncReq {
        String id, token, name, pubkey; int udpPort;
        List<String> localEndpoints = new ArrayList<>();
        List<String> unconnected = new ArrayList<>();
        List<String> prflx = new ArrayList<>();
    }
    static final class SyncResp {
        String ip, cidr, serverUdp;
        long now, rendezvousAt;
        final List<PeerInfo> peers = new ArrayList<>();
        final List<PunchHint> punchHints = new ArrayList<>();
        final Map<String, String> relays = new HashMap<>();
    }
    static final class PeerInfo {
        String id, name, ip, pubkey;
        boolean online;
        final List<String> endpoints = new ArrayList<>();
    }
    static final class PunchHint {
        String targetId;
        long at;
        final List<String> endpoints = new ArrayList<>();
    }
}
