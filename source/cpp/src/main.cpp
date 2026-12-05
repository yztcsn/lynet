// lynet C++ Windows client (MinGW64 build)
// Minimal data plane: HTTP register/sync, UDP punch, raw/encrypted packets, Wintun.
#include <winsock2.h>
#include <windows.h>
#include <ws2tcpip.h>
#include <iphlpapi.h>
#include <winhttp.h>
#include <bcrypt.h>
#include "crypto.h"
#include "json.h"
#include "stream.h"
#include "proxy.h"
#include "ctl.h"
#include "wintun.h"

#include <algorithm>
#include <atomic>
#include <cstdio>
#include <cwchar>
#include <cwctype>
#include <cstring>
#include <ctime>
#include <fstream>
#include <iostream>
#include <map>
#include <memory>
#include <mutex>
#include <random>
#include <regex>
#include <sstream>
#include <string>
#include <thread>
#include <utility>
#include <vector>
#include <set>

#pragma comment(lib, "ws2_32.lib")
#pragma comment(lib, "iphlpapi.lib")
#pragma comment(lib, "winhttp.lib")
#pragma comment(lib, "bcrypt.lib")

using namespace std;

static const int MAGIC0 = 0x4c, MAGIC1 = 0x59, VERSION = 1;
static const string CLIENT_VERSION = "1.0.29";
static const int TYPE_PUNCH = 1, TYPE_DATA = 2, TYPE_FAST = 3, TYPE_RAW = 4;
static const int INNER_IP = 1, INNER_PING = 2, INNER_PONG = 3, INNER_STREAM = 4, INNER_KEEP = 5, INNER_RELAY = 7;
static const uint8_t RELAY_REQUEST = 1, RELAY_FORWARD = 2;
// Server-relay envelopes. Pure forwarder: the server never decrypts.
// Up  : 'L' 'Y' 'R' 1 | target(8) | origin(8) | toklen(1) | token(N) | LY frame
// Down: 'L' 'Y' 'F' 1 | origin(8) | LY frame
static const int RELAY_UP0 = 0x4c, RELAY_UP1 = 0x59, RELAY_UP2 = 0x52;
static const int RELAY_DOWN0 = 0x4c, RELAY_DOWN1 = 0x59, RELAY_DOWN2 = 0x46;
static const uint8_t RELAY_ENV_VER = 1;
static const size_t RELAY_UP_HEAD = 4 + 8 + 8 + 1, RELAY_DOWN_HEAD = 4 + 8;
static const string SERVER_RELAY_ID = "ffffffffffffffff";

static string jsonEscape(const string& s); // 定义在下方，saveToken/注册请求提前使用

struct Config {
    string server = "47.108.48.69:7788";
    string secret;
    string name = "DELL_CPP";
    string iface = "lynet";
    string cidr;            // 安装脚本从 /api/join 写入，注册前即可识别虚拟网段
    int mtu = 1400; // 物理网卡通常 1500，隧道封装约 100 字节，留足余量避免 IP 分片
    int listen = 7789;
    bool rawMode = true;
    bool fastMode = true;
    string mode = "tun";
    string socks = "127.0.0.1:11080";
    vector<string> forwards;
    vector<int> blockedPorts;
    vector<string> lanNetworks;
    vector<string> excludeNetworks; // 不可作为 UDP 打洞候选的 overlay/容器网段
    string token;                   // 服务端下发的节点令牌，持久化避免重启被 403
    string migrationServer;         // last heartbeat-server migration applied
    int64_t migrationSeq = 0;       // guards against stale migration instructions
    // 激进打洞：对长期打不通的公网候选做端口预测 + 随机端口扫描，
    // 并用 peer-reflexive 回包确认新路径。默认开启。
    bool aggressivePunch = true;
    string control = "127.0.0.1:11079";
    bool noTray = true;
};

static std::string envPath(const char* name) {
    char buf[MAX_PATH] = {0};
    DWORD n = GetEnvironmentVariableA(name, buf, MAX_PATH);
    return n ? string(buf, n) : string();
}

static bool readFile(const string& path, string& out) {
    ifstream f(path, ios::binary);
    if (!f) return false;
    out.assign(istreambuf_iterator<char>(f), istreambuf_iterator<char>());
    return true;
}

static void writeFile(const string& path, const string& data) {
    ofstream f(path, ios::binary | ios::trunc);
    f.write(data.data(), data.size());
}

static string dataDir() {
    string d = envPath("ProgramData");
    if (d.empty()) d = "C:\\ProgramData";
    return d + "\\lynet";
}

static Config loadConfig() {
    Config c;
    string path = dataDir() + "\\lynet.json";
    string s;
    if (readFile(path, s)) {
        JsonParser jp(s);
        Json j = jp.parse();
        if (!j.str("server").empty()) c.server = j.str("server");
        if (!j.str("secret").empty()) c.secret = j.str("secret");
        if (!j.str("name").empty()) c.name = j.str("name");
        if (!j.str("iface").empty()) c.iface = j.str("iface");
        if (!j.str("cidr").empty()) c.cidr = j.str("cidr");
        if (j.integer("mtu")) c.mtu = j.integer("mtu");
        if (j.integer("listen")) c.listen = j.integer("listen");
        c.rawMode = j.has("raw_mode") ? j.boolean("raw_mode", true) : true;
        c.fastMode = j.has("fast_mode") ? j.boolean("fast_mode", true) : true;
        c.aggressivePunch = j.has("aggressive_punch") ? j.boolean("aggressive_punch", true) : true;
        if (!j.str("mode").empty()) c.mode = j.str("mode");
        if (!j.str("socks").empty()) c.socks = j.str("socks");
        if (!j.str("control").empty()) c.control = j.str("control");
        c.noTray = j.has("no_tray") ? j.boolean("no_tray", true) : true;
        if (j.has("forwards")) for (auto& v : j.get("forwards").arr) if (v.type == Json::Str) c.forwards.push_back(v.s);
        if (j.has("blocked_ports")) for (auto& v : j.get("blocked_ports").arr) if (v.type == Json::Num) c.blockedPorts.push_back((int)v.num);
        if (j.has("lan_networks")) for (auto& v : j.get("lan_networks").arr) if (v.type == Json::Str) c.lanNetworks.push_back(v.s);
        if (j.has("exclude_networks")) {
            for (auto& v : j.get("exclude_networks").arr) if (v.type == Json::Str) c.excludeNetworks.push_back(v.s);
        } else {
            c.excludeNetworks = {"172.16.0.0/12", "10.147.0.0/16", "10.242.0.0/16"};
        }
        c.token = j.str("token");
        c.migrationServer = j.str("migration_server");
        if (j.has("migration_seq")) {
            // Older builds wrote this setting as a JSON string via saveSetting.
            const Json& ms = j.get("migration_seq");
            c.migrationSeq = ms.type == Json::Str ? (int64_t)atoll(ms.s.c_str()) : (int64_t)ms.num;
        }
        if (!j.has("blocked_ports")) c.blockedPorts.push_back(9993);
    }
    return c;
}

struct Identity {
    uint8_t id[8] = {0};
    uint8_t priv[32] = {0};
    uint8_t pub[32] = {0};
};

static Identity loadIdentity() {
    Identity id;
    string path = dataDir() + "\\identity.json";
    string s;
    if (readFile(path, s)) {
        JsonParser jp(s);
        Json j = jp.parse();
        string sid = j.str("id"), spriv = j.str("privkey"), spub = j.str("pubkey");
        if (sid.size() == 16 && hexDecode(sid, id.id, 8) && base64Decode(spriv, id.priv, 32) && base64Decode(spub, id.pub, 32)) {
            // 自愈：旧版本因 libsodium 加载失败把公钥写成全零（X25519 低阶点），
            // 导致对端 ECDH 失败、只能靠 raw 明文通信；Linux 对端无法协商 raw 时
            // 就完全不通。检测到全零公钥时用私钥重算并写回。
            bool allZero = true;
            for (int i = 0; i < 32; i++) if (id.pub[i]) { allZero = false; break; }
            if (allZero) {
                uint8_t fixed[32];
                if (x25519PubFromPriv(id.priv, fixed)) {
                    memcpy(id.pub, fixed, 32);
                    ostringstream oss2;
                    oss2 << "{\"id\":\"" << hexEncode(id.id,8) << "\",\"privkey\":\""
                         << base64Encode(id.priv,32) << "\",\"pubkey\":\""
                         << base64Encode(id.pub,32) << "\"}";
                    writeFile(path, oss2.str());
                    printf("[identity] 检测到全零公钥（低阶点），已用私钥重算修复\n");
                } else {
                    printf("[identity] ERROR: 无法重算公钥，libsodium 加载失败\n");
                }
            }
            return id;
        }
    }
    x25519Generate(id.priv, id.pub);
    HCRYPTPROV h;
    if (CryptAcquireContext(&h, NULL, NULL, PROV_RSA_FULL, CRYPT_VERIFYCONTEXT)) {
        CryptGenRandom(h, 8, id.id);
        CryptReleaseContext(h, 0);
    } else {
        mt19937_64 rng((uint64_t)time(NULL));
        uint64_t v = rng();
        memcpy(id.id, &v, 8);
    }
    Json out;
    out.type = Json::Obj;
    out.obj["id"] = Json(); out.obj["id"].type = Json::Str; out.obj["id"].s = hexEncode(id.id, 8);
    out.obj["privkey"] = Json(); out.obj["privkey"].type = Json::Str; out.obj["privkey"].s = base64Encode(id.priv, 32);
    out.obj["pubkey"] = Json(); out.obj["pubkey"].type = Json::Str; out.obj["pubkey"].s = base64Encode(id.pub, 32);
    ostringstream oss;
    oss << "{\"id\":\"" << hexEncode(id.id,8) << "\",\"privkey\":\"" << base64Encode(id.priv,32)
        << "\",\"pubkey\":\"" << base64Encode(id.pub,32) << "\"}";
    writeFile(path, oss.str());
    return id;
}

static uint64_t nowMs() { return GetTickCount64(); }
static string isoNowFrom(uint64_t ms) {
    time_t t = (time_t)(ms / 1000);
    struct tm tm = {}; localtime_s(&tm, &t);
    char b[64]; strftime(b, sizeof(b), "%Y-%m-%dT%H:%M:%S", &tm);
    return string(b);
}
static string isoNow() { return isoNowFrom(nowMs()); }

static string httpPost(const string& server, const string& path, const string& body, const string& secret,
                       const string& token = "") {
    string host = server, portStr = "7788";
    size_t colon = server.find(':');
    if (colon != string::npos) { host = server.substr(0, colon); portStr = server.substr(colon + 1); }
    wstring whost(host.begin(), host.end()), wpath, wport(portStr.begin(), portStr.end());
    wpath.assign(path.begin(), path.end());
    if (wpath.empty() || wpath[0] != L'/') wpath.insert(wpath.begin(), L'/');
    HINTERNET sess = WinHttpOpen(L"lynet-cpp/1.0", WINHTTP_ACCESS_TYPE_NO_PROXY, WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
    if (!sess) return "";
    // 默认 WinHTTP 超时可达数十秒，网络异常时会把启动流程整个卡住。
    // 信令请求本身很小，3~8 秒足够；失败后由上层快速重试。
    WinHttpSetTimeouts(sess, 3000, 3000, 5000, 8000);
    HINTERNET conn = WinHttpConnect(sess, whost.c_str(), (INTERNET_PORT)_wtoi(wport.c_str()), 0);
    if (!conn) { WinHttpCloseHandle(sess); return ""; }
    HINTERNET req = WinHttpOpenRequest(conn, L"POST", wpath.c_str(), NULL, WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES, 0);
    if (!req) { WinHttpCloseHandle(conn); WinHttpCloseHandle(sess); return ""; }
    wstring hdr = L"Content-Type: application/json\r\nX-Lynet-Secret: ";
    hdr += wstring(secret.begin(), secret.end());
    if (!token.empty()) {
        hdr += L"\r\nX-Lynet-Token: ";
        hdr += wstring(token.begin(), token.end());
    }
    WinHttpAddRequestHeaders(req, hdr.c_str(), (DWORD)-1, WINHTTP_ADDREQ_FLAG_ADD | WINHTTP_ADDREQ_FLAG_REPLACE);
    WinHttpSendRequest(req, NULL, 0, (LPVOID)body.data(), (DWORD)body.size(), (DWORD)body.size(), 0);
    WinHttpReceiveResponse(req, NULL);
    string resp;
    DWORD got = 0;
    char buf[8192];
    while (WinHttpReadData(req, buf, sizeof(buf), &got) && got) resp.append(buf, got);
    WinHttpCloseHandle(req); WinHttpCloseHandle(conn); WinHttpCloseHandle(sess);
    return resp;
}

// httpGetUrl performs a GET for JSON APIs and the HTTPS discovery page.
static string httpGetUrl(const string& url) {
    string rest = url, scheme = "http";
    size_t sep = rest.find("://");
    if (sep != string::npos) {
        scheme = rest.substr(0, sep);
        rest = rest.substr(sep + 3);
    }
    size_t slash = rest.find('/');
    string authority = slash == string::npos ? rest : rest.substr(0, slash);
    string path = slash == string::npos ? string("/") : rest.substr(slash);
    string host = authority, portStr = scheme == "https" ? "443" : "80";
    size_t colon = authority.find(':');
    if (colon != string::npos) {
        host = authority.substr(0, colon);
        portStr = authority.substr(colon + 1);
    }
    bool secure = scheme == "https";
    wstring whost(host.begin(), host.end()), wpath(path.begin(), path.end()), wport(portStr.begin(), portStr.end());
    HINTERNET sess = WinHttpOpen(L"lynet-cpp/1.0",
        secure ? WINHTTP_ACCESS_TYPE_DEFAULT_PROXY : WINHTTP_ACCESS_TYPE_NO_PROXY,
        WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
    if (!sess) return "";
    WinHttpSetTimeouts(sess, 4000, 4000, 6000, 10000);
    HINTERNET conn = WinHttpConnect(sess, whost.c_str(), (INTERNET_PORT)_wtoi(wport.c_str()), 0);
    if (!conn) { WinHttpCloseHandle(sess); return ""; }
    HINTERNET req = WinHttpOpenRequest(conn, L"GET", wpath.c_str(), NULL, WINHTTP_NO_REFERER,
        WINHTTP_DEFAULT_ACCEPT_TYPES, secure ? WINHTTP_FLAG_SECURE : 0);
    if (!req) { WinHttpCloseHandle(conn); WinHttpCloseHandle(sess); return ""; }
    string resp;
    if (WinHttpSendRequest(req, NULL, 0, NULL, 0, 0, 0) && WinHttpReceiveResponse(req, NULL)) {
        DWORD got = 0;
        char buf[8192];
        while (WinHttpReadData(req, buf, sizeof(buf), &got) && got) resp.append(buf, got);
    }
    WinHttpCloseHandle(req); WinHttpCloseHandle(conn); WinHttpCloseHandle(sess);
    return resp;
}

static string normalizeServerAddr(const string& input) {
    string v = input;
    size_t a = v.find_first_not_of(" \t\r\n");
    if (a == string::npos) return "";
    size_t b = v.find_last_not_of(" \t\r\n");
    v = v.substr(a, b - a + 1);
    if (!v.empty() && v.back() == '/') v.pop_back();
    size_t scheme = v.find("://");
    if (scheme != string::npos) v = v.substr(scheme + 3);
    if (v.empty()) return "";
    string host = v, portStr = "7788";
    size_t colon = v.find(':');
    if (colon != string::npos) {
        host = v.substr(0, colon);
        portStr = v.substr(colon + 1);
    }
    int port = atoi(portStr.c_str());
    if (host.empty() || port < 1 || port > 65535) return "";
    return host + ":" + to_string(port);
}

static bool sameServerAddr(const string& a, const string& b) {
    return a.size() == b.size() && equal(a.begin(), a.end(), b.begin(), [](char x, char y) {
        return tolower((unsigned char)x) == tolower((unsigned char)y);
    });
}

// discoverServer reads the current heartbeat server from the public fallback page.
static string discoverServer() {
    string body = httpGetUrl("https://example.invalid/discovery1");
    if (body.empty()) return "";
    try {
        regex quoted("\"(?:server|heartbeat|heartbeat_server|addr|address|endpoint)\"\\s*:\\s*\"([^\"]+)\"", regex::icase);
        smatch m;
        if (regex_search(body, m, quoted)) {
            string v = normalizeServerAddr(m[1].str());
            if (!v.empty()) return v;
        }
        regex labeled("(?:server|heartbeat|heartbeat_server|addr|address|endpoint)\\s*[:=]\\s*([A-Za-z0-9][A-Za-z0-9.\\-]*)(?::(\\d{2,5}))?", regex::icase);
        string::const_iterator it = body.cbegin();
        while (regex_search(it, body.cend(), m, labeled)) {
            string v = m[1].str();
            if (m[2].matched) v += ":" + m[2].str();
            string norm = normalizeServerAddr(v);
            if (!norm.empty() && norm != "example.invalid:443") return norm;
            it = m.suffix().first;
        }
        regex hostPort("\\b((?:\\d{1,3}\\.){3}\\d{1,3}|(?:[A-Za-z0-9-]+\\.)+[A-Za-z]{2,}):(\\d{2,5})\\b");
        it = body.begin();
        while (regex_search(it, body.cend(), m, hostPort)) {
            string norm = normalizeServerAddr(m[1].str() + ":" + m[2].str());
            if (!norm.empty() && norm != "example.invalid:443") return norm;
            it = m.suffix().first;
        }
    } catch (...) {
        return "";
    }
    return "";
}

// CandProbe 是单个候选地址的探测状态：first/alive/down 都是 tick 毫秒。
// 私网候选连续无回包时会被降级（分数降到 0），让真正可达的公网地址接管。
struct CandProbe {
    uint64_t first = 0;
    uint64_t alive = 0;
    uint64_t down = 0;
    bool logged = false;
};

struct Peer {
    uint8_t id[8] = {0};
    uint8_t pub[32] = {0};
    string name, platform;
    uint32_t ip = 0;
    uint64_t activeKey = 0;           // 唯一真相源: 原子 (ip<<32)|port, 0=无直连
    bool hasActive = false;
    bool rawOK = false;
    bool fastOK = false;
    uint32_t seq = 0;
    uint64_t lastRecv = 0, lastSend = 0;
    // confirmedRx is refreshed by PONG or real data only. One-way control
    // packets must not stop the server from pairing an unreachable peer.
    uint64_t confirmedRx = 0;
    vector<sockaddr_in> cands;
    map<uint64_t, CandProbe> probe;   // 候选地址 -> 探测状态（受 g_peerMu 保护）
    uint8_t key[32] = {0};
    uint8_t fastKey[32] = {0};
    uint8_t mask[20] = {0};
    int activeScore = 0;
    uint64_t activeSeen = 0;
    // 激进打洞的扫描窗口状态（受 g_peerMu 保护）
    uint64_t scanStart = 0;
    int scanRound = 0;
    // 首次发现时间（GetTickCount64 毫秒）。对称 NAT 下双方 lastRecv 恒为 0，
    // 若以 lastRecv 为扫描硬门槛就会互相等待、扫描永不启动。改用上线后宽限期
    // 兜底，单方主动扫描即可撞开对端映射。
    uint64_t firstSeen = 0;
    // 对端最近一次打进来的源端口：对称 NAT 每换目标就重新分配端口（通常 +1
    // 递增），这是预测它"分配给我们"的端口的最佳基线。
    uint32_t lastPort = 0;
    uint64_t rttMs = 0;
    bool online = false;
    // Reverse route learned from a forwarded packet: this peer is reachable via relayVia.
    string relayVia;
    uint64_t relayViaAt = 0;
};

static const uint64_t PRFLX_TTL_MS = 120000;
static const int MAX_PRFLX_PER_PEER = 8;
static const uint64_t CONFIRMED_RX_TIMEOUT_MS = 12000;
static const uint64_t RELAY_ROUTE_TTL_MS = 300000;

static Config g_cfg;
static Identity g_id;
static SOCKET g_udp = INVALID_SOCKET;

// saveSetting persists one string field into lynet.json while preserving all
// other user settings. Used for token, server, secret and migration state.
static void saveSetting(const string& key, const string& value) {
    string path = dataDir() + "\\lynet.json";
    string s;
    Json all;
    if (readFile(path, s)) {
        JsonParser jp(s);
        all = jp.parse();
    } else {
        all.type = Json::Obj;
    }
    Json field; field.type = Json::Str; field.s = value;
    all.obj[key] = field;
    ostringstream oss;
    oss << "{";
    bool first = true;
    for (auto& kv : all.obj) {
        if (!first) oss << ",";
        first = false;
        oss << "\"" << kv.first << "\":";
        const Json& v = kv.second;
        if (v.type == Json::Str) oss << "\"" << jsonEscape(v.s) << "\"";
        else if (v.type == Json::Num) oss << (int64_t)v.num;
        else if (v.type == Json::Bool) oss << (v.b ? "true" : "false");
        else if (v.type == Json::Arr) {
            oss << "[";
            bool f2 = true;
            for (auto& e : v.arr) {
                if (!f2) oss << ",";
                f2 = false;
                if (e.type == Json::Str) oss << "\"" << jsonEscape(e.s) << "\"";
                else if (e.type == Json::Num) oss << (int64_t)e.num;
                else if (e.type == Json::Bool) oss << (e.b ? "true" : "false");
            }
            oss << "]";
        } else oss << "null";
    }
    oss << "}";
    writeFile(path, oss.str());
}

// saveToken 把注册得到的节点令牌持久化回 lynet.json，避免重启被服务端 403 拒绝。
static void saveToken(const string& token) {
    if (g_cfg.token == token) return;
    saveSetting("token", token);
    g_cfg.token = token;
}
static string g_token, g_ip = "10.88.0.7", g_cidr = "10.88.0.0/16", g_serverUdp;
static string g_lastSync, g_lastError;
static recursive_mutex g_peerMu;
static map<string, Peer> g_peers;
// Peer-reflexive endpoints observed in inbound packets: peer hex ID -> endpoint -> tick.
static map<string, map<string, uint64_t>> g_prflx;
// Administrator-configured relay routes: target hex ID -> relay hex ID.
static map<string, string> g_relayRoutes;
// Server-side toggle: relay node pairs with no direct path and no explicit relay.
static bool g_defaultServerRelay = false;

// findPeerLocked returns a stable peer pointer; caller must hold g_peerMu.
static Peer* findPeerLocked(const string& key) {
    auto it = g_peers.find(key);
    return it == g_peers.end() ? NULL : &it->second;
}

// DirectedHint 是服务端下发的定向打洞任务：在 at（Unix 秒）时刻朝指定节点的
// 实时公网地址发包，与对端同时打开 NAT 映射。g_hints 受 g_hintMu 保护。
struct DirectedHint {
    uint8_t id[8] = {0};
    vector<sockaddr_in> eps;
    int64_t at = 0;
};
static recursive_mutex g_hintMu;
static vector<DirectedHint> g_hints;
static int64_t g_lastDirectedAt = 0; // 上次执行定向打洞的 at，避免同一时隙重复
// 服务端时钟 - 本机时钟（Unix 秒）。会合 at 来自服务端，本机时钟若偏差
// 几秒就会永远错过打洞窗口；用每次 sync 的 now 字段校准。
static atomic<int64_t> g_clockOffset(0);
// g_peers 只插入不删除，std::map 节点地址稳定，锁外持有 Peer* 是安全的。
// Peer 必须保持可拷贝（sendKeep 的 PeerSnap 会整份复制），所以热字段不能用
// std::atomic 成员，改用 GCC __atomic builtins 对 POD 字段做原子访问。
// x86-64 上对齐的 1/4/8 字节原子操作是单条指令，无锁开销。
static inline uint64_t packAddr(const sockaddr_in& a) {
    return (uint64_t(uint32_t(a.sin_addr.S_un.S_addr)) << 32) | uint16_t(a.sin_port);
}
static inline sockaddr_in addrFromKey(uint64_t k) {
    sockaddr_in a = {};
    a.sin_family = AF_INET;
    a.sin_port = (unsigned short)k;
    a.sin_addr.S_un.S_addr = (uint32_t)(k >> 32);
    return a;
}
static inline uint64_t aload(const uint64_t& v) { return __atomic_load_n(&v, __ATOMIC_ACQUIRE); }
static inline void astore(uint64_t& v, uint64_t x) { __atomic_store_n(&v, x, __ATOMIC_RELEASE); }
static inline uint32_t aload32(const uint32_t& v) { return __atomic_load_n(&v, __ATOMIC_ACQUIRE); }
static inline void astore32(uint32_t& v, uint32_t x) { __atomic_store_n(&v, x, __ATOMIC_RELEASE); }
static inline bool aloadb(const bool& v) { return __atomic_load_n(&v, __ATOMIC_ACQUIRE); }
static inline void astoreb(bool& v, bool x) { __atomic_store_n(&v, x, __ATOMIC_RELEASE); }
static inline int aloadi(const int& v) { return __atomic_load_n(&v, __ATOMIC_ACQUIRE); }
static inline void astori(int& v, int x) { __atomic_store_n(&v, x, __ATOMIC_RELEASE); }
atomic<bool> g_run(true);
atomic<int> g_exitCode(0);
atomic<bool> g_tunReady(false); // 虚拟网卡地址是否读回校验成功（诊断用）
// 本地网段快照。旧实现只 push_back 不清空，sendKeep 每 2 秒、syncLoop 每 10 秒
// 各调用一次 localEndpoints()，几小时后累积数千条重复项；endpointScore() 又在
// 每个收到的数据包上遍历它，CPU 逐步被打满、UDP 丢包，TCP 反复降窗，表现为
// 下载一段时间后掉到几十 KB/s 再慢慢恢复。现在每次调用整体替换为去重快照。
static vector<pair<uint32_t,uint32_t>> g_localNets;
static atomic<uint64_t> g_rxPkts(0), g_txPkts(0), g_udpDrop(0), g_tunDrop(0);
static void streamHandle(Peer& p, const uint8_t* f, size_t n);
static bool sameAddr(const sockaddr_in& a, const sockaddr_in& b);
static string endpointString(const sockaddr_in& a);
static string keyOf(const uint8_t id[8]) { return string((const char*)id, 8); }

static void deriveKey(Peer& p) {
    uint8_t shared[32];
    if (!x25519ScalarMult(shared, g_id.priv, p.pub)) {
        memset(p.key, 0, 32); memset(p.fastKey, 0, 32); memset(p.mask, 0, 20);
        memset(shared, 0, 32);
    }
    uint8_t salt[16];
    if (memcmp(g_id.id, p.id, 8) < 0) { memcpy(salt, g_id.id, 8); memcpy(salt + 8, p.id, 8); }
    else { memcpy(salt, p.id, 8); memcpy(salt + 8, g_id.id, 8); }
    hkdfSha256(shared, 32, salt, 16, "lynet-session-v1", p.key);
    hkdfSha256(p.key, 32, NULL, 0, "lynet-fast-header-v1", p.fastKey);
    static const uint8_t zeros[20] = {0};
    static const uint8_t maskNonce[12] = {'l','y','n','e','t','-','h','e','a','d','e','r'};
    uint8_t tag[16];
    aesGcmEncrypt(p.fastKey, maskNonce, zeros, 20, NULL, 0, p.mask, tag);
}

static uint32_t ipToUint(const string& s) { return inet_addr(s.c_str()); }

// 从 g_cidr 解析虚拟网段（主机序），缓存供热路径快速判断。
static uint32_t g_virtualNet = 0, g_virtualMask = 0;
static atomic<uint64_t> g_virtualDrop(0);
struct NetRange { uint32_t net, mask; };
static vector<NetRange> g_excludeNets; // overlay/容器网段（ZeroTier/Docker 等）
static void updateVirtualNet() {
    size_t slash = g_cidr.find('/');
    if (slash == string::npos) { g_virtualNet = g_virtualMask = 0; } else {
        int bits = atoi(g_cidr.substr(slash + 1).c_str());
        if (bits <= 0 || bits > 32) { g_virtualNet = g_virtualMask = 0; } else {
            uint32_t ip = ntohl(inet_addr(g_cidr.substr(0, slash).c_str()));
            uint32_t mask = ~0u << (32 - bits);
            g_virtualNet = ip & mask;
            g_virtualMask = mask;
        }
    }
    // 解析 exclude_networks：这些网段的地址在对端 overlay 内部可达，
    // 但从公网不可达，一旦作为候选就会形成隧道套隧道。
    g_excludeNets.clear();
    for (const string& cidr : g_cfg.excludeNetworks) {
        size_t s = cidr.find('/');
        if (s == string::npos) continue;
        int bits = atoi(cidr.substr(s + 1).c_str());
        if (bits <= 0 || bits > 32) continue;
        uint32_t ip = ntohl(inet_addr(cidr.substr(0, s).c_str()));
        uint32_t mask = ~0u << (32 - bits);
        g_excludeNets.push_back({ip & mask, mask});
    }
}

// isVirtualAddr 判断 sockaddr_in 的地址是否是 lynet 虚拟网段内部地址。
// 这类地址绝不能作为 UDP 打洞候选：发往它的包会被系统路由回本机
// Wintun 网卡，又被 TUN 读循环重新封装发出，形成自激流量环路。
// 注意：参数名不能叫 s_addr（winsock2.h 将其定义为 S_un.S_addr 宏）。
static bool isVirtualAddr(uint32_t addr32 /* 网络字节序 */) {
    return g_virtualMask && ((ntohl(addr32) & g_virtualMask) == g_virtualNet);
}

// isOverlayAddr 判断地址是否落在第三方 overlay/容器网段（ZeroTier/Docker 等）。
// 与 isVirtualAddr 分开：网卡枚举/选路仍用 isVirtualAddr，避免把 172.16.x
// 的企业物理网卡误判为虚拟网卡；只有打洞候选/收发包才额外排除 overlay 段。
static bool isOverlayAddr(uint32_t addr32 /* 网络字节序 */) {
    uint32_t h = ntohl(addr32);
    for (const NetRange& r : g_excludeNets) {
        if ((h & r.mask) == r.net) return true;
    }
    return false;
}

// getAdaptersBuf 用动态缓冲调用 GetAdaptersAddresses。
// 固定 15KB 缓冲在装了 Hyper-V/VMware/WSL/Docker 的机器上会 ERROR_BUFFER_OVERFLOW
// 并直接返回空，导致 localEndpoints 不上报私网地址、地址读回校验失败、物理网卡选错，
// 表现为"同一 NAT 后的 Windows 节点互相无法直连，而 Linux 节点正常"。
static vector<uint8_t> getAdaptersBuf() {
    ULONG len = 0;
    GetAdaptersAddresses(AF_INET, GAA_FLAG_SKIP_ANYCAST | GAA_FLAG_SKIP_MULTICAST | GAA_FLAG_SKIP_DNS_SERVER,
                         NULL, NULL, &len);
    if (len < 15000) len = 15000;
    for (int attempt = 0; attempt < 3; attempt++) {
        vector<uint8_t> buf(len + 4096);
        ULONG ret = GetAdaptersAddresses(AF_INET, GAA_FLAG_SKIP_ANYCAST | GAA_FLAG_SKIP_MULTICAST | GAA_FLAG_SKIP_DNS_SERVER,
                                         NULL, (IP_ADAPTER_ADDRESSES*)buf.data(), &len);
        if (ret == NO_ERROR) return buf;
        if (ret != ERROR_BUFFER_OVERFLOW) break;
    }
    return vector<uint8_t>();
}

// isVirtualIfaceName 判断网卡是否是虚拟/隧道网卡（ZeroTier / Docker / VMware
// VMnet / Hyper-V / WSL / VirtualBox / WireGuard 等）。
// 这些网卡上的 IPv4 地址只在其各自的虚拟网络内部有效，不是公网或普通局域网
// 可达的 UDP 地址。一旦上报给服务端，所有对端都会拿到一条"看着很近、其实是
// 黑洞"的候选：打洞包永远没有回包，直连状态长期为"否"。更隐蔽的危害是它会被
// 算进 g_localNets，让 endpointScore() 把对端同网段的虚拟地址误判成"同一局域网"
// （优先级 3），压过真正可达的公网地址（1），把流量牢牢钉死在死路上。
static bool isVirtualIfaceName(const wchar_t* name) {
    if (!name || !*name) return false;
    wstring s(name);
    for (auto& c : s) c = (wchar_t)towlower(c);
    static const wchar_t* prefixes[] = {
        L"zerotier", L"zt", L"vethernet", L"vmware", L"vmnet", L"virtualbox",
        L"vbox", L"docker", L"br-", L"veth", L"virbr", L"lxcbr", L"cni",
        L"flannel", L"kube", L"tap", L"tun", L"wg", L"wintun", L"openvpn",
        L"wireguard", L"tailscale", L"isatap", L"teredo", L"npcap",
        L"loopback", L"bluetooth", L"hamachi", L"radmin"
    };
    for (const wchar_t* p : prefixes) {
        size_t n = wcslen(p);
        if (s.size() >= n && s.compare(0, n, p) == 0) return true;
    }
    // 覆盖名称里带括号/后缀的情况，如 "Ethernet 2 (ZeroTier One)"。
    static const wchar_t* keywords[] = {
        L"zerotier", L"vethernet", L"virtualbox", L"hyper-v", L"vmware",
        L"docker", L"wsl", L"wireguard", L"openvpn", L"tailscale"
    };
    for (const wchar_t* k : keywords)
        if (s.find(k) != wstring::npos) return true;
    return false;
}

static vector<string> localEndpoints() {
    vector<string> out;
    vector<pair<uint32_t,uint32_t>> nets;
    vector<uint8_t> buf = getAdaptersBuf();
    if (buf.empty()) return out;
    wstring ifaceW(g_cfg.iface.begin(), g_cfg.iface.end());
    for (IP_ADAPTER_ADDRESSES* a = (IP_ADAPTER_ADDRESSES*)buf.data(); a; a = a->Next) {
        // 跳过 lynet 自己的虚拟网卡：它的地址是隧道内部地址，
        // 当成打洞候选上报会让所有节点把流量发进隧道，形成自激环路。
        // Wintun 的 FriendlyName 实际是 "<iface> Tunnel"，需前缀匹配。
        if (a->FriendlyName && (!_wcsicmp(a->FriendlyName, ifaceW.c_str()) ||
            (!wcsnicmp(a->FriendlyName, ifaceW.c_str(), ifaceW.size()) &&
             wcsstr(a->FriendlyName + ifaceW.size(), L"Tunnel")))) continue;
        // 跳过虚拟网卡：其地址只在虚拟网络内部有效，上报后会让对端朝黑洞打洞。
        if (a->FriendlyName && isVirtualIfaceName(a->FriendlyName)) continue;
        for (IP_ADAPTER_UNICAST_ADDRESS* u = a->FirstUnicastAddress; u; u = u->Next) {
            sockaddr_in* sa = (sockaddr_in*)u->Address.lpSockaddr;
            if (sa->sin_family != AF_INET || sa->sin_addr.S_un.S_addr == INADDR_LOOPBACK) continue;
            if (isVirtualAddr(sa->sin_addr.S_un.S_addr)) continue;
            char s[64];
            snprintf(s, sizeof(s), "%s:%d", inet_ntoa(sa->sin_addr), g_cfg.listen);
            out.push_back(s);
            ULONG mask = 0;
            for (IP_ADAPTER_PREFIX* px = a->FirstPrefix; px; px = px->Next) {
                if (px->PrefixLength > 0 && px->PrefixLength <= 32) { mask = px->PrefixLength; break; }
            }
            if (mask) {
                uint32_t ip = ntohl(sa->sin_addr.S_un.S_addr);
                uint32_t m = ~0u << (32 - mask); // 主机序掩码
                uint32_t net = ip & m;
                bool dup = false;
                for (auto& e : nets) if (e.first == net && e.second == m) { dup = true; break; }
                if (!dup) nets.push_back({net, m});
            }
        }
    }
    // endpointScore() 只在持有 g_peerMu 时读 g_localNets，这里同锁整体替换快照。
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        g_localNets.swap(nets);
    }
    return out;
}

static bool parseAddrPort(const string& s, sockaddr_in& out) {
    size_t c = s.find(':');
    if (c == string::npos || c == 0) return false;
    string host = s.substr(0, c), port = s.substr(c + 1);
    memset(&out, 0, sizeof(out));
    out.sin_family = AF_INET;
    out.sin_port = htons((unsigned short)atoi(port.c_str()));
    out.sin_addr.S_un.S_addr = inet_addr(host.c_str());
    return out.sin_addr.S_un.S_addr != INADDR_NONE;
}

static void udpSendTo(const sockaddr_in& addr, const uint8_t* p, int n) {
    // 兜底：绝不允许把隧道封包发往 lynet 虚拟网段或第三方 overlay 网段，
    // 否则会形成自激环路 / 隧道套隧道。
    if (isVirtualAddr(addr.sin_addr.S_un.S_addr) || isOverlayAddr(addr.sin_addr.S_un.S_addr)) {
        g_virtualDrop.fetch_add(1, memory_order_relaxed);
        return;
    }
    int r = sendto(g_udp, (const char*)p, n, 0, (sockaddr*)&addr, sizeof(addr));
    if (r == n) g_txPkts.fetch_add(1, memory_order_relaxed);
    else g_udpDrop.fetch_add(1, memory_order_relaxed);
}

#ifndef IP_UNICAST_IF
#define IP_UNICAST_IF 31
#endif

// adapterHasIPv4 读回检查网卡是否真的配上了指定 IPv4 地址。
// netsh 返回 0 不代表配置生效（全新网卡首次初始化时可能静默失败）。
static bool adapterHasIPv4(const string& iface, uint32_t wantAddr /* 网络字节序 */) {
    vector<uint8_t> buf = getAdaptersBuf();
    if (buf.empty()) return false;
    wstring ifaceW(iface.begin(), iface.end());
    for (IP_ADAPTER_ADDRESSES* a = (IP_ADAPTER_ADDRESSES*)buf.data(); a; a = a->Next) {
        bool isOurs = (a->FriendlyName && !_wcsicmp(a->FriendlyName, ifaceW.c_str()));
        if (!isOurs && a->FriendlyName && !wcsnicmp(a->FriendlyName, ifaceW.c_str(), ifaceW.size()))
            isOurs = wcsstr(a->FriendlyName + ifaceW.size(), L"Tunnel") != NULL;
        if (!isOurs) continue;
        for (IP_ADAPTER_UNICAST_ADDRESS* u = a->FirstUnicastAddress; u; u = u->Next) {
            sockaddr_in* sa = (sockaddr_in*)u->Address.lpSockaddr;
            if (sa->sin_family == AF_INET && sa->sin_addr.S_un.S_addr == wantAddr) return true;
        }
    }
    return false;
}

// runHidden 静默执行系统命令（SYSTEM 计划任务 PATH 可能不含 System32，须传绝对路径）。
static bool runHidden(const string& exe, const string& args) {
    string line = "\"" + exe + "\" " + args;
    vector<char> buf(line.begin(), line.end());
    buf.push_back(0);
    STARTUPINFOA si; memset(&si, 0, sizeof(si)); si.cb = sizeof(si);
    si.dwFlags = STARTF_USESHOWWINDOW; si.wShowWindow = SW_HIDE;
    PROCESS_INFORMATION pi; memset(&pi, 0, sizeof(pi));
    if (!CreateProcessA(NULL, buf.data(), NULL, NULL, FALSE, CREATE_NO_WINDOW, NULL, NULL, &si, &pi)) return false;
    WaitForSingleObject(pi.hProcess, 15000);
    DWORD code = 1;
    GetExitCodeProcess(pi.hProcess, &code);
    CloseHandle(pi.hThread);
    CloseHandle(pi.hProcess);
    return code == 0;
}

static string netshPath() {
    char dir[MAX_PATH] = {0};
    GetWindowsDirectoryA(dir, MAX_PATH);
    return string(dir) + "\\System32\\netsh.exe";
}

// setHighMetric 把虚拟网卡接口 metric 调到最大，避免 Windows 把发往服务端/
// 对端公网地址的 UDP 包路由到隧道网卡（源 IP 变成虚拟 IP 会引发自激环路）。
static void setHighMetric(const string& name) {
    runHidden(netshPath(), "interface ipv4 set interface \"" + name + "\" metric=9999");
}

// adapterHasGateway 判断网卡是否配置了默认网关（0.0.0.0/0）。
// 全新虚拟机常有多块虚拟网卡，必须选中真正能出公网的那块，否则打洞包源 IP 错误。
static bool adapterHasGateway(IP_ADAPTER_ADDRESSES* a) {
    for (IP_ADAPTER_GATEWAY_ADDRESS* g = a->FirstGatewayAddress; g; g = g->Next) {
        if (g->Address.lpSockaddr && g->Address.lpSockaddr->sa_family == AF_INET) {
            sockaddr_in* sa = (sockaddr_in*)g->Address.lpSockaddr;
            if (sa->sin_addr.S_un.S_addr != INADDR_ANY) return true;
        }
    }
    return false;
}

// primaryPhysicalIfIndex 选出主物理网卡索引：跳过回环、down 状态、lynet 网卡
// 本身（注意 Wintun 的 FriendlyName 实际是 "<iface> Tunnel"），以及地址落在
// 虚拟网段内的网卡。优先选有默认网关的网卡，避免多网卡虚拟机选错出口。
static uint32_t primaryPhysicalIfIndex() {
    vector<uint8_t> buf = getAdaptersBuf();
    if (buf.empty()) return 0;
    wstring ifaceW(g_cfg.iface.begin(), g_cfg.iface.end());
    uint32_t fallback = 0;
    for (IP_ADAPTER_ADDRESSES* a = (IP_ADAPTER_ADDRESSES*)buf.data(); a; a = a->Next) {
        if (a->OperStatus != IfOperStatusUp) continue;
        if (a->IfType == IF_TYPE_SOFTWARE_LOOPBACK) continue;
        // FriendlyName 可能是 "lynet Tunnel"，用前缀匹配跳过所有 lynet 网卡
        if (a->FriendlyName && (!_wcsicmp(a->FriendlyName, ifaceW.c_str()) ||
            (!wcsnicmp(a->FriendlyName, ifaceW.c_str(), ifaceW.size()) &&
             wcsstr(a->FriendlyName + ifaceW.size(), L"Tunnel")))) continue;
        // 虚拟网卡不能当主出口：ZeroTier 之类会把默认路由劫走，选中它等于断网。
        if (a->FriendlyName && isVirtualIfaceName(a->FriendlyName)) continue;
        bool hasPhysical = false;
        for (IP_ADAPTER_UNICAST_ADDRESS* u = a->FirstUnicastAddress; u; u = u->Next) {
            sockaddr_in* sa = (sockaddr_in*)u->Address.lpSockaddr;
            if (sa->sin_family != AF_INET || sa->sin_addr.S_un.S_addr == INADDR_LOOPBACK) continue;
            if (isVirtualAddr(sa->sin_addr.S_un.S_addr)) continue;
            hasPhysical = true;
            break;
        }
        if (!hasPhysical) continue;
        if (adapterHasGateway(a)) return a->IfIndex;
        if (!fallback) fallback = a->IfIndex;
    }
    return fallback;
}

// bindOutboundInterface 用 IP_UNICAST_IF 把 UDP socket 出站锁定到物理网卡，
// 保证注册包和打洞包的源 IP 不会是虚拟地址。该选项只影响内核选路，不影响收包。
static void bindOutboundInterface() {
    uint32_t idx = primaryPhysicalIfIndex();
    if (!idx) return;
    uint32_t v = htonl(idx); // Windows 要求网络字节序的接口索引
    if (setsockopt(g_udp, IPPROTO_IP, IP_UNICAST_IF, (const char*)&v, sizeof(v)) != 0)
        printf("[udp] IP_UNICAST_IF failed %d\n", WSAGetLastError());
}

// physicalMtu 返回主物理网卡的 MTU。隧道 MTU 必须按它扣掉封装开销，
// 否则 Wintun 收 2700 字节的 IP 包，加 UDP 头后必然超过物理 1500，
// 被拆成 IP 分片；分片丢包会让 TCP 反复降窗，表现为"开局很慢、慢慢爬"。
static uint32_t primaryPhysicalMtu() {
    uint32_t idx = primaryPhysicalIfIndex();
    if (!idx) return 0;
    vector<uint8_t> buf = getAdaptersBuf();
    if (buf.empty()) return 0;
    for (IP_ADAPTER_ADDRESSES* a = (IP_ADAPTER_ADDRESSES*)buf.data(); a; a = a->Next)
        if (a->IfIndex == idx) return a->Mtu;
    return 0;
}

static int effectiveTunnelMtu() {
    int mtu = g_cfg.mtu > 0 ? g_cfg.mtu : 1400;
    uint32_t phys = primaryPhysicalMtu();
    // raw 封装 24 + IP 20 + UDP 8 = 52；加密封装 48+16+20+8 = 92。
    // 统一留 100 字节，确保任何模式都不分片。
    if (phys >= 576 && mtu > (int)phys - 100) mtu = (int)phys - 100;
    return mtu < 576 ? 576 : mtu;
}

static void randomBytes(uint8_t* p, int n) {
    HCRYPTPROV h;
    if (CryptAcquireContext(&h, NULL, NULL, PROV_RSA_FULL, CRYPT_VERIFYCONTEXT)) {
        CryptGenRandom(h, n, p); CryptReleaseContext(h, 0);
    } else for (int i = 0; i < n; i++) p[i] = rand();
}

// GCM 的 nonce 只要求同一密钥下不重复，不要求密码学随机。
// 原实现每包都 CryptAcquireContext + CryptGenRandom（内核态），是吞吐瓶颈。
// 启动时取 4 字节随机前缀，之后用原子计数器拼出 12 字节唯一 nonce。
static uint8_t g_noncePrefix[4] = {0};
static atomic<uint64_t> g_nonceCounter(0);
static void initFastNonce() { randomBytes(g_noncePrefix, 4); }
static inline void fastNonce(uint8_t out[12]) {
    memcpy(out, g_noncePrefix, 4);
    uint64_t c = g_nonceCounter.fetch_add(1, memory_order_relaxed);
    for (int i = 0; i < 8; i++) out[4 + i] = uint8_t(c >> (8 * i));
}

// seal 写入调用方提供的缓冲：高速隧道下每包一次 vector 堆分配会让分配器
// 成为热点并在突发时产生延迟尖峰；调用方都是同步 sendto，缓冲可安全复用。
static void seal(Peer& p, int typ, const vector<uint8_t>& inner, vector<uint8_t>& out) {
    if (g_cfg.fastMode && aloadb(p.fastOK) && !g_cfg.rawMode && typ == TYPE_DATA && inner.size() > 20 && inner[0] == INNER_IP) {
        uint8_t header[20] = {MAGIC0, MAGIC1, VERSION, TYPE_FAST};
        memcpy(header + 4, g_id.id, 8);
        memcpy(header + 12, p.id, 8);
        out.resize(48 + inner.size());
        for (int i = 0; i < 20; i++) out[i] = header[i] ^ p.mask[i];
        uint8_t nonce[12]; fastNonce(nonce);
        memcpy(&out[20], nonce, 12);
        uint8_t tag[16], dummy = 0;
        aesGcmEncrypt(p.fastKey, nonce, &dummy, 0, header, 20, &dummy, tag);
        memcpy(&out[32], tag, 16);
        memcpy(&out[48], inner.data(), inner.size());
        return;
    }
    if (g_cfg.rawMode && aloadb(p.rawOK)) {
        out.resize(24 + inner.size());
        out[0]=MAGIC0; out[1]=MAGIC1; out[2]=VERSION; out[3]=TYPE_RAW;
        memcpy(&out[4], g_id.id, 8); memcpy(&out[12], p.id, 8);
        uint32_t seq = htonl(__atomic_add_fetch(&p.seq, 1, __ATOMIC_RELAXED));
        memcpy(&out[20], &seq, 4);
        memcpy(&out[24], inner.data(), inner.size());
        return;
    }
    out.resize(32 + inner.size() + 16);
    out[0]=MAGIC0; out[1]=MAGIC1; out[2]=VERSION; out[3]=(uint8_t)typ;
    memcpy(&out[4], g_id.id, 8); memcpy(&out[12], p.id, 8);
    uint8_t nonce[12]; fastNonce(nonce);
    memcpy(&out[20], nonce, 12);
    uint8_t tag[16];
    aesGcmEncrypt(p.key, nonce, inner.data(), inner.size(), out.data(), 20, &out[32], tag);
    memcpy(&out[32 + inner.size()], tag, 16);
}



// udpSendSafe 是所有节点间封包的唯一出口：硬拦截发往虚拟网段的封包。
// 这类包会被系统路由回本机 Wintun 网卡，又被 TUN 读循环二次封装，
// 形成自激环路并瞬间打满上行带宽（实测 600~700Mbps）。
static void udpSendSafe(const sockaddr_in& addr, const uint8_t* p, int n) {
    if (isVirtualAddr(addr.sin_addr.S_un.S_addr)) {
        g_virtualDrop++;
        return;
    }
    udpSendTo(addr, p, n);
}

static void sendToPeer(Peer& p, int typ, const vector<uint8_t>& inner) {
    // 线程本地缓冲：sendto 在返回前已把数据拷进内核，可立即复用。
    static thread_local vector<uint8_t> pkt;
    seal(p, typ, inner, pkt);

    // 发包热路径：只原子读 active 快照，完全不碰 g_peerMu。
    // 直连健康时数据包只发 active 一条路径，绝不能向其它候选发散：
    // 服务端下发的每个 peer 最多带 16 个历史/私网端点，一起发等于
    // 把每个包复制十几份，上行带宽被放大、对端被重复包淹没，吞吐腰斩。
    uint64_t key = aload(p.activeKey);
    uint64_t seen = aload(p.activeSeen);
    uint64_t now = GetTickCount64();
    if (key && now - seen <= 3000) {
        udpSendSafe(addrFromKey(key), pkt.data(), (int)pkt.size());
        return;
    }
    // 冷路径：未直连或 active 超过 3 秒无回包（黑洞）才向所有候选发散，
    // 此时才需要锁保护 cands 的遍历。
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        for (auto& a : p.cands) udpSendSafe(a, pkt.data(), (int)pkt.size());
    }
}

// Relay envelopes are authenticated by the outer session between sender and
// relay, so the relay can trust the origin ID only when it matches that sender.
static vector<uint8_t> encodeRelayRequest(const uint8_t target[8], const uint8_t origin[8],
                                          const uint8_t* inner, size_t n) {
    vector<uint8_t> out(18 + n);
    out[0] = INNER_RELAY; out[1] = RELAY_REQUEST;
    memcpy(&out[2], target, 8);
    memcpy(&out[10], origin, 8);
    if (n) memcpy(&out[18], inner, n);
    return out;
}

static vector<uint8_t> encodeRelayForward(const uint8_t origin[8], const uint8_t* inner, size_t n) {
    vector<uint8_t> out(10 + n);
    out[0] = INNER_RELAY; out[1] = RELAY_FORWARD;
    memcpy(&out[2], origin, 8);
    if (n) memcpy(&out[10], inner, n);
    return out;
}

static bool decodeRelay(const uint8_t* in, size_t n, uint8_t& mode,
                        uint8_t target[8], uint8_t origin[8],
                        const uint8_t** payload, size_t* payloadLen) {
    if (n < 10 || in[0] != INNER_RELAY) return false;
    mode = in[1];
    if (mode == RELAY_REQUEST) {
        if (n < 18) return false;
        memcpy(target, in + 2, 8);
        memcpy(origin, in + 10, 8);
        *payload = in + 18; *payloadLen = n - 18;
        return true;
    }
    if (mode == RELAY_FORWARD) {
        memset(target, 0, 8);
        memcpy(origin, in + 2, 8);
        *payload = in + 10; *payloadLen = n - 10;
        return true;
    }
    return false;
}

// relayFor returns the relay node key for p, or empty when direct should win.
static string relayFor(Peer& p) {
    string key = keyOf(p.id);
    uint64_t confirmed = aload(p.confirmedRx);
    if (aloadb(p.hasActive) && confirmed && (nowMs() - confirmed) < CONFIRMED_RX_TIMEOUT_MS) return "";
    lock_guard<recursive_mutex> lk(g_peerMu);
    string self = hexEncode(g_id.id, 8);
    auto it = g_relayRoutes.find(key);
    if (it != g_relayRoutes.end() && it->second != key && it->second != self) return it->second;
    if (!p.relayVia.empty() && p.relayVia != key && p.relayVia != self
        && (nowMs() - p.relayViaAt) < RELAY_ROUTE_TTL_MS) return p.relayVia;
    if (g_defaultServerRelay) return SERVER_RELAY_ID;
    return "";
}

// sendToServerRelay wraps an end-to-end sealed frame for server forwarding.
static void sendToServerRelay(Peer& p, const vector<uint8_t>& inner);

// sendToPeerRouted applies relay routes only to real data frames. Probe packets
// stay direct so hole punching and path quality tracking are never masked.
static void sendToPeerRouted(Peer& p, int typ, const vector<uint8_t>& inner) {
    if (typ == TYPE_DATA && !inner.empty() && (inner[0] == INNER_IP || inner[0] == INNER_STREAM)) {
        string via = relayFor(p);
        if (via == SERVER_RELAY_ID) {
            sendToServerRelay(p, inner);
            return;
        }
        if (!via.empty()) {
            Peer* rp = NULL;
            {
                lock_guard<recursive_mutex> lk(g_peerMu);
                rp = findPeerLocked(via);
            }
            if (rp && rp != &p) {
                vector<uint8_t> wrapped = encodeRelayRequest(p.id, g_id.id, inner.data(), inner.size());
                sendToPeer(*rp, TYPE_DATA, wrapped);
                return;
            }
        }
    }
    sendToPeer(p, typ, inner);
}

// sendToServerRelay seals a real data frame for the target end-to-end, then
// wraps it in an upstream 'L' 'Y' 'R' envelope for the coordination server to
// forward. The server never sees plaintext.
static void sendToServerRelay(Peer& p, const vector<uint8_t>& inner) {
    if (g_serverUdp.empty() || g_token.empty()) return;
    size_t c = g_serverUdp.find(':');
    if (c == string::npos) return;
    sockaddr_in addr = {};
    addr.sin_family = AF_INET;
    addr.sin_port = htons((unsigned short)atoi(g_serverUdp.substr(c+1).c_str()));
    addr.sin_addr.S_un.S_addr = inet_addr(g_serverUdp.substr(0,c).c_str());
    // Always use the standard full-encryption frame for relaying, even if the
    // peers once negotiated fast/raw on a now-broken direct path. This keeps all
    // three clients interoperable and avoids plaintext via raw mode.
    static thread_local vector<uint8_t> frame;
    frame.resize(32 + inner.size() + 16);
    frame[0]=MAGIC0; frame[1]=MAGIC1; frame[2]=VERSION; frame[3]=TYPE_DATA;
    memcpy(&frame[4], g_id.id, 8); memcpy(&frame[12], p.id, 8);
    uint8_t nonce[12]; fastNonce(nonce);
    memcpy(&frame[20], nonce, 12);
    uint8_t tag[16];
    aesGcmEncrypt(p.key, nonce, inner.data(), inner.size(), frame.data(), 20, &frame[32], tag);
    memcpy(&frame[32 + inner.size()], tag, 16);
    size_t tk = g_token.size() > 255 ? 255 : g_token.size();
    vector<uint8_t> env(RELAY_UP_HEAD + tk + frame.size());
    env[0]=RELAY_UP0; env[1]=RELAY_UP1; env[2]=RELAY_UP2; env[3]=RELAY_ENV_VER;
    memcpy(&env[4], p.id, 8);
    memcpy(&env[12], g_id.id, 8);
    env[20] = (uint8_t)tk;
    if (tk) memcpy(&env[21], g_token.data(), tk);
    if (!frame.empty()) memcpy(&env[21+tk], frame.data(), frame.size());
    udpSendTo(addr, env.data(), (int)env.size());
}

static string encodeKeep(const vector<string>& items) {
    string out;
    unsigned char n = 0;
    for (auto& s : items) if (s.size() < 255) n++;
    out += char(n);
    for (auto& s : items) {
        if (s.size() >= 255) continue;
        out += char(s.size());
        out += s;
    }
    return out;
}

static vector<string> decodeKeep(const uint8_t* p, size_t n) {
    vector<string> out;
    if (!n) return out;
    int cnt = p[0]; size_t off = 1;
    for (int i = 0; i < cnt && off < n; i++) {
        size_t l = p[off++];
        if (off + l > n) break;
        out.push_back(string((const char*)p + off, l));
        off += l;
    }
    return out;
}

static int endpointScore(const sockaddr_in& a) {
    uint32_t ip = ntohl(a.sin_addr.S_un.S_addr);
    for (auto& n : g_cfg.lanNetworks) {
        size_t slash = n.find('/');
        if (slash == string::npos) continue;
        uint32_t net = ntohl(inet_addr(n.substr(0, slash).c_str()));
        int bits = atoi(n.substr(slash + 1).c_str());
        if (bits <= 0 || bits > 32) continue;
        uint32_t mask = ~0u << (32 - bits);
        if ((ip & mask) == (net & mask)) return 4;
    }
    for (auto& n : g_localNets) if ((ip & n.second) == n.first) return 3;
    uint8_t b0 = uint8_t(ip >> 24), b1 = uint8_t((ip >> 16) & 255);
    if (b0 == 10 || (b0 == 172 && b1 >= 16 && b1 <= 31) || (b0 == 192 && b1 == 168)) return 2;
    return 1;
}

// 私网候选无回包降级参数（与 Go 版一致）：连续 6 秒只有出包没有回包，
// 就把该私网候选降到 0 分，让可达的公网地址（1 分）接管；30 秒后重试。
// 多站点同用 192.168.1.0/24 时，对端上报的私网地址在本机看似"同网段"
// （3/4 分）却只在对端本地可达，它长期霸占最高优先级正是
// "有出包、零回包、直连永远为否"的成因。
static const uint64_t PRIV_PROBE_TIMEOUT = 6000;
static const uint64_t PRIV_PROBE_COOLDOWN = 30000;

// 记录"刚朝该地址发过一次探测包"，连续无回包则降级。调用方必须持有 g_peerMu。
static void noteProbeLocked(Peer& p, const sockaddr_in& a, uint64_t now) {
    if (endpointScore(a) < 2) return; // 公网候选是兜底路径，不能降级
    CandProbe& c = p.probe[packAddr(a)];
    if (c.down) {
        if (now < c.down) return;      // 冷却中，等冷却结束再重新评估
        c.down = 0; c.first = now;     // 冷却结束，开启新一轮观察窗口
    }
    if (!c.first || c.alive > c.first) c.first = now;
    if (now - c.first < PRIV_PROBE_TIMEOUT) return;
    c.down = now + PRIV_PROBE_COOLDOWN;
    if (!c.logged) {
        c.logged = true;
        printf("[peer %s] 私网候选 %s 连续 %llus 无回包，降级 %llus 优先走公网\n",
               hexEncode(p.id, 8).c_str(), endpointString(a).c_str(),
               (unsigned long long)(PRIV_PROBE_TIMEOUT / 1000),
               (unsigned long long)(PRIV_PROBE_COOLDOWN / 1000));
    }
}

// 记录该地址确实回过包（PONG 或真实数据），清除降级标记。调用方必须持有 g_peerMu。
static void noteAliveLocked(Peer& p, const sockaddr_in& a, uint64_t now) {
    auto it = p.probe.find(packAddr(a));
    if (it == p.probe.end()) return;
    it->second.alive = now;
    it->second.down = 0;
    it->second.first = now;
    it->second.logged = false;
}

// 带降级的候选打分：已判定为黑洞的私网候选返回 0，低于任何公网地址。
// 调用方必须持有 g_peerMu。
static int scoreForLocked(Peer& p, const sockaddr_in& a, uint64_t now) {
    int s = endpointScore(a);
    if (s < 2) return s;
    auto it = p.probe.find(packAddr(a));
    if (it != p.probe.end() && it->second.down && now < it->second.down) return 0;
    return s;
}

// 自环报文计数（供状态接口观察）
static atomic<uint64_t> g_loopDrop(0);

// isLoopedTunnelPacket 判断从 Wintun 读出的包是否是本机隧道封包被路由回虚拟网卡：
// IPv4 + UDP + 目的 IP 落在虚拟网段 + UDP 载荷带 lynet 魔数。
// 不依赖目的端口：对端可能从任意端口发包，只要载荷是本协议的封包就判定为自环。
// fast 头的魔数被会话掩码隐藏，逐个会话还原后校验。
static bool isLoopedTunnelPacket(const uint8_t* ip, size_t n) {
    if (n < 20 || (ip[0] >> 4) != 4 || ip[9] != 17) return false;
    size_t ihl = size_t(ip[0] & 15) * 4;
    if (ihl < 20 || n < ihl + 8) return false;
    uint32_t dst = 0;
    memcpy(&dst, ip + 16, 4);
    if (!isVirtualAddr(dst)) return false;
    const uint8_t* payload = ip + ihl + 8;
    size_t pn = n - ihl - 8;
    if (pn < 4) return false;
    if (payload[0] == MAGIC0 && payload[1] == MAGIC1 && payload[2] == VERSION) return true;
    if (pn >= 20) {
        lock_guard<recursive_mutex> lk(g_peerMu);
        for (auto& kv : g_peers) {
            const uint8_t* m = kv.second.mask;
            if (!m[0]) continue;
            if ((payload[0] ^ m[0]) == MAGIC0 && (payload[1] ^ m[1]) == MAGIC1 && (payload[2] ^ m[2]) == VERSION) return true;
        }
    }
    return false;
}

static bool blockedIPv4(const uint8_t* ip, size_t n) {
    if (g_cfg.blockedPorts.empty() || n < 20 || (ip[0] >> 4) != 4) return false;
    size_t ihl = size_t(ip[0] & 15) * 4;
    if (ihl < 20 || n < ihl + 4 || (ip[9] != 6 && ip[9] != 17)) return false;
    int sport = (ip[ihl] << 8) | ip[ihl + 1];
    int dport = (ip[ihl + 2] << 8) | ip[ihl + 3];
    for (int p : g_cfg.blockedPorts) if (p > 0 && p <= 65535 && (sport == p || dport == p)) return true;
    return false;
}

static uint64_t nowUnixNano() {
    FILETIME ft; GetSystemTimeAsFileTime(&ft);
    uint64_t v = (uint64_t(ft.dwHighDateTime) << 32) | ft.dwLowDateTime;
    return (v - 116444736000000000ULL) * 100;
}

static bool sameAddr(const sockaddr_in& a, const sockaddr_in& b) {
    return a.sin_addr.S_un.S_addr == b.sin_addr.S_un.S_addr && a.sin_port == b.sin_port;
}

// replyTo 把回应包发回"这个包的来源地址"。
//
// 传统打洞里对端只从已知候选发探测，回 active 就够了。但端口预测扫描会从
// 未知源端口打进来；如果 PONG 仍发往旧 active，扫描方永远收不到确认，
// 扫了也白扫。来源就是当前 active 时走正常发包路径（保留黑洞发散逻辑），
// 否则直接封装后发回该源地址。
static void replyTo(Peer& p, const sockaddr_in& from, const vector<uint8_t>& inner) {
    uint64_t key = aload(p.activeKey);
    if (key && aloadb(p.hasActive) && key == packAddr(from)) {
        sendToPeer(p, TYPE_DATA, inner);
        return;
    }
    if (isVirtualAddr(from.sin_addr.S_un.S_addr)) return;
    vector<uint8_t> pkt;
    seal(p, TYPE_DATA, inner, pkt);
    udpSendSafe(from, pkt.data(), (int)pkt.size());
}

static void handleInner(Peer& p, const uint8_t* inner, size_t n, const sockaddr_in& from);

static void handleRelay(Peer& p, const uint8_t* inner, size_t n, const sockaddr_in& from) {
    uint8_t mode = 0, target[8] = {0}, origin[8] = {0};
    const uint8_t* payload = NULL;
    size_t payloadLen = 0;
    if (!decodeRelay(inner, n, mode, target, origin, &payload, &payloadLen)) return;
    if (!payload || !payloadLen || payload[0] == INNER_RELAY) return; // no nested relay
    string key = keyOf(p.id);
    if (mode == RELAY_REQUEST) {
        if (memcmp(origin, p.id, 8) != 0) return; // origin must match authenticated sender
        if (memcmp(target, g_id.id, 8) == 0) {
            handleInner(p, payload, payloadLen, from);
            return;
        }
        Peer* tp = NULL;
        {
            lock_guard<recursive_mutex> lk(g_peerMu);
            tp = findPeerLocked(keyOf(target));
        }
        if (!tp || tp == &p) return;
        vector<uint8_t> fwd = encodeRelayForward(origin, payload, payloadLen);
        sendToPeer(*tp, TYPE_DATA, fwd); // direct: never re-enter relay routing
        return;
    }
    if (mode == RELAY_FORWARD) {
        if (memcmp(origin, g_id.id, 8) == 0 || memcmp(origin, p.id, 8) == 0) return;
        Peer* op = NULL;
        {
            lock_guard<recursive_mutex> lk(g_peerMu);
            op = findPeerLocked(keyOf(origin));
            if (op) { op->relayVia = key; op->relayViaAt = nowMs(); }
        }
        handleInner(op ? *op : p, payload, payloadLen, from);
    }
}

static void handleInner(Peer& p, const uint8_t* inner, size_t n, const sockaddr_in& from) {
    if (!n) return;
    if (inner[0] == INNER_RELAY) {
        handleRelay(p, inner, n, from);
        return;
    }
    if (inner[0] == INNER_KEEP) {
        auto items = decodeKeep(inner + 1, n - 1);
        bool fast = false, raw = false;
        for (auto& s : items) {
            if (s == "fast=1") fast = true;
            else if (s == "raw=1") raw = true;
            else {
                sockaddr_in a;
                if (parseAddrPort(s, a) && !isVirtualAddr(a.sin_addr.S_un.S_addr)
                    && !isOverlayAddr(a.sin_addr.S_un.S_addr)
                    && a.sin_addr.S_un.S_addr != ipToUint(g_ip)) {
                    lock_guard<recursive_mutex> lk(g_peerMu);
                    bool exists = false;
                    for (auto& c : p.cands) if (sameAddr(c, a)) { exists = true; break; }
                    if (!exists && p.cands.size() < 16) p.cands.push_back(a);
                }
            }
        }
        if (fast) astoreb(p.fastOK, true);
        if (raw && g_cfg.rawMode) astoreb(p.rawOK, true);
    } else if (inner[0] == INNER_IP) {
        extern void tunWrite(const uint8_t*, size_t);
        if (!blockedIPv4(inner + 1, n - 1)) tunWrite(inner + 1, n - 1);
    } else if (inner[0] == INNER_PING && n >= 9) {
        vector<uint8_t> reply(9);
        reply[0] = INNER_PONG;
        memcpy(&reply[1], inner + 1, 8);
        // 回到**来源地址**：端口扫描/对称 NAT 打洞只有这样才能收到确认。
        replyTo(p, from, reply);
    } else if (inner[0] == INNER_PONG && n >= 9) {
        uint64_t ts = 0;
        for (int i = 0; i < 8; i++) ts = (ts << 8) | inner[1 + i];
        if (ts) {
            uint64_t rtt = nowUnixNano() - ts;
            astore(p.rttMs, rtt / 1000000);
        }
    } else if (inner[0] == INNER_STREAM) {
        streamHandle(p, inner + 1, n - 1);
    }
}

// parseEndpoint 解析 "a.b.c.d:port"。
static bool parseEndpoint(const string& s, sockaddr_in& out) {
    size_t c = s.rfind(':');
    if (c == string::npos || c == 0) return false;
    out = {};
    out.sin_family = AF_INET;
    out.sin_port = htons((unsigned short)atoi(s.substr(c + 1).c_str()));
    out.sin_addr.S_un.S_addr = inet_addr(s.substr(0, c).c_str());
    return out.sin_addr.S_un.S_addr != INADDR_NONE;
}

// notePrflx records an authenticated inbound source endpoint for later sync
// reporting. Virtual and overlay addresses are excluded to avoid tunnel loops.
static void notePrflx(const uint8_t id[8], const sockaddr_in& from) {
    if (!from.sin_port || from.sin_addr.S_un.S_addr == INADDR_NONE) return;
    if (isVirtualAddr(from.sin_addr.S_un.S_addr) || isOverlayAddr(from.sin_addr.S_un.S_addr)) return;
    string peer = hexEncode(id, 8);
    string endpoint = endpointString(from);
    uint64_t now = GetTickCount64();
    lock_guard<recursive_mutex> lk(g_peerMu);
    map<string, uint64_t>& eps = g_prflx[peer];
    for (auto it = eps.begin(); it != eps.end();) {
        if (now - it->second > PRFLX_TTL_MS) it = eps.erase(it);
        else ++it;
    }
    eps[endpoint] = now;
    while (eps.size() > (size_t)MAX_PRFLX_PER_PEER) {
        auto oldest = eps.begin();
        for (auto it = eps.begin(); it != eps.end(); ++it) {
            if (it->second < oldest->second) oldest = it;
        }
        eps.erase(oldest);
    }
}

// prflxReports encodes observed endpoints as "<peer-id>=<ip:port>" strings.
static vector<string> prflxReports() {
    uint64_t now = GetTickCount64();
    vector<string> out;
    lock_guard<recursive_mutex> lk(g_peerMu);
    for (auto& kv : g_prflx) {
        for (auto& ep : kv.second) {
            if (now - ep.second <= PRFLX_TTL_MS) out.push_back(kv.first + "=" + ep.first);
        }
    }
    return out;
}

static void handleUdpPacket(const uint8_t* pkt, int n, const sockaddr_in& from) {
    if (n < 24) return;
    // Downstream server-relay envelope: 'L' 'Y' 'F' 1 | origin(8) | LY frame.
    // Delivered by the server, not the origin itself: decrypt with the origin's
    // session, learn a reverse server route, dispatch inner data, but never
    // touch direct-path bookkeeping (candidates / active / confirmedRx).
    if (pkt[0] == RELAY_DOWN0 && pkt[1] == RELAY_DOWN1 && pkt[2] == RELAY_DOWN2 &&
        pkt[3] == RELAY_ENV_VER && (size_t)n > RELAY_DOWN_HEAD) {
        uint8_t originId[8];
        memcpy(originId, pkt + 4, 8);
        if (memcmp(originId, g_id.id, 8) != 0) {
            Peer* op = NULL;
            {
                lock_guard<recursive_mutex> lk(g_peerMu);
                op = findPeerLocked(keyOf(originId));
                if (op) { op->relayVia = SERVER_RELAY_ID; op->relayViaAt = nowMs(); }
            }
            const uint8_t* frame = pkt + RELAY_DOWN_HEAD;
            int fn = n - (int)RELAY_DOWN_HEAD;
            if (op && fn >= 48 && frame[0] == MAGIC0 && frame[1] == MAGIC1 &&
                frame[2] == VERSION && frame[3] == TYPE_DATA) {
                static thread_local vector<uint8_t> srvInner;
                srvInner.resize(fn - 48);
                if (aesGcmDecrypt(op->key, frame + 20, frame + 32, fn - 48,
                                  frame + fn - 16, frame, 20, srvInner.data())) {
                    sockaddr_in fake = from; // data frames (InnerIP/Stream) ignore 'from'
                    handleInner(*op, srvInner.data(), srvInner.size(), fake);
                    return;
                }
            }
        }
        return;
    }
    // 源地址落在虚拟网段内，说明是隧道自身报文被路由回来的产物，
    // 不可能是真实对端的物理地址；丢弃以免污染活跃路径与候选列表。
    if (isVirtualAddr(from.sin_addr.S_un.S_addr)) return;
    int typ = 0;
    // 收包线程独占该缓冲；handleInner 内的所有消费（tunWrite / Mux::handle）
    // 都是同步复制，返回即可复用，避免每包一次堆分配。
    static thread_local vector<uint8_t> inner;
    Peer* pp = NULL;
    // 只在"找到 Peer"这件事上持锁，拿到指针后立即释放。g_peers 只插入不删除，
    // std::map 节点地址稳定，指针在锁外始终有效；密钥/mask 握手时写一次后只读。
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        if (pkt[0] == MAGIC0 && pkt[1] == MAGIC1 && pkt[2] == VERSION && pkt[3] == TYPE_RAW) {
            typ = TYPE_RAW;
            auto it = g_peers.find(keyOf(pkt + 4));
            if (it == g_peers.end()) return;
            pp = &it->second;
            inner.assign(pkt + 24, pkt + n);
        } else if (pkt[0] == MAGIC0 && pkt[1] == MAGIC1 && pkt[2] == VERSION && (pkt[3] == TYPE_DATA || pkt[3] == TYPE_PUNCH)) {
            typ = pkt[3];
            auto it = g_peers.find(keyOf(pkt + 4));
            if (it == g_peers.end() || n < 48) return;
            pp = &it->second;
            inner.resize(n - 48);
            if (!aesGcmDecrypt(pp->key, pkt + 20, pkt + 32, n - 48, pkt + n - 16, pkt, 20, inner.data())) return;
        } else if (n >= 49) {
            // Fast: 头被会话掩码隐藏，遍历 peers 用 tag 认领。
            for (auto& kv : g_peers) {
                Peer& cand = kv.second;
                if (!aloadb(cand.fastOK)) continue;
                uint8_t h[20];
                for (int i = 0; i < 20; i++) h[i] = pkt[i] ^ cand.mask[i];
                if (h[0] != MAGIC0 || h[1] != MAGIC1 || h[2] != VERSION || h[3] != TYPE_FAST) continue;
                uint8_t dummy = 0;
                if (!aesGcmDecrypt(cand.fastKey, pkt + 20, &dummy, 0, pkt + 32, h, 20, &dummy)) continue;
                typ = TYPE_FAST;
                pp = &cand;
                inner.assign(pkt + 48, pkt + n);
                break;
            }
            if (!pp) return;
        } else return;
    }

    uint64_t now = GetTickCount64();
    // 记录对端最近的真实源端口，供端口预测扫描当基线。
    if (from.sin_port) astore32(pp->lastPort, (uint32_t)ntohs(from.sin_port));
    notePrflx(pp->id, from);
    bool isKeep = !inner.empty() && inner[0] == INNER_KEEP;
    bool isPong = !inner.empty() && inner[0] == INNER_PONG;
    bool isPing = !inner.empty() && inner[0] == INNER_PING;
    // PUNCH/KEEP/PING 都是对端单方面发出的探测包，只能证明"它→我"单向通，
    // 不能证明"我→它"可达。旧逻辑里 PING 被视为普通数据包，对端每 2 秒向
    // 全部候选发 PING，我方收到后按静态分数把 active 切到某条私网地址；
    // 该地址实际不可达时 ACK 全发进黑洞、对端 TCP 掉到几十 KB/s，3 秒后才
    // 切回，于是出现"过一段时间降速、慢慢恢复"的循环。
    // 规则：只有 PONG（我主动探测的回包，双向可达铁证）和真正的数据包
    // 可以接管 active；探测包只能加入候选列表。
    bool isCtl = typ == TYPE_PUNCH || isKeep || isPing;
    if (!isCtl || isPong) astore(pp->confirmedRx, now);
    // active 决策全部走原子快照，收包热路径无锁。
    // 顺序：先写 active/activeKey/activeScore，最后 astoreb(hasActive) 发布；
    // 发包线程 acquire 读到 hasActive=true 时其它字段必然已可见。
    if (!aloadb(pp->hasActive)) {
        if (!isCtl || isPong) {
            int sc;
            {
                // 建立直连是一次性动作，允许加锁维护"无回包降级"状态。
                lock_guard<recursive_mutex> lk(g_peerMu);
                noteAliveLocked(*pp, from, now);
                sc = scoreForLocked(*pp, from, now);
            }
            astore(pp->activeKey, packAddr(from));
            astori(pp->activeScore, sc); astore(pp->activeSeen, now);
            astoreb(pp->hasActive, true);
        }
    } else if (aload(pp->activeKey) == packAddr(from)) {
        // 热路径：绝大多数数据包来自当前 active，只做一次原子写刷新计时。
        // 探测包不刷新活跃计时，避免单向地址被永久锁成 active。
        if (!isCtl) astore(pp->activeSeen, now);
    } else {
        // 冷路径才计算分数：下载时该分支几乎不进入，避免每包遍历本地网段表。
        // 私网候选的降级状态需要加锁读写，因此合并在同一个临界区里完成。
        int sc;
        {
            lock_guard<recursive_mutex> lk(g_peerMu);
            // PONG 与真实数据都证明"我发出去、它回了"，用于清除降级标记；
            // 必须在打分之前，刚恢复的地址要立刻拿回原本的优先级。
            if (!isCtl || isPong) noteAliveLocked(*pp, from, now);
            sc = scoreForLocked(*pp, from, now);
        }
        uint64_t seen = aload(pp->activeSeen);
        bool take = isPong || (!isCtl && (seen == 0 || now - seen > 3000 || sc > aloadi(pp->activeScore)));
        if (take) {
            // PONG 双向可达，最高优先级锁定；数据包来自实际回包地址，
            // 当前 active 超 3 秒无真正回包时无条件接管；其余只允许更高分
            // （同局域网）地址在路径健康时接管。
            printf("[peer %s] 活跃地址 %s 切换到 %s(score=%d)%s\n",
                   hexEncode(pp->id,8).c_str(), endpointString(addrFromKey(aload(pp->activeKey))).c_str(),
                   endpointString(from).c_str(), sc, isPong ? " [PONG确认]" : isCtl ? " [控制包]" : "");
            astore(pp->activeKey, packAddr(from));
            astori(pp->activeScore, sc); astore(pp->activeSeen, now);
        }
    }
    if (isCtl) {
        // 候选表只在控制包（低频）时增删，这里才加锁。
        lock_guard<recursive_mutex> lk(g_peerMu);
        bool exists = false;
        for (auto& c : pp->cands) if (sameAddr(c, from)) { exists = true; break; }
        if (!exists && pp->cands.size() < 16) pp->cands.push_back(from);
    }
    astore(pp->lastRecv, now);
    astoreb(pp->online, true);
    handleInner(*pp, inner.data(), inner.size(), from);
}

string g_proxySocks, g_myIp;
vector<string> g_proxyForwards;
static mutex g_muxesMu;
static map<string, shared_ptr<Mux>> g_muxes;

shared_ptr<Mux> muxForIp(const string& ip) {
    string key;
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        uint32_t want = ipToUint(ip);
        for (auto& kv : g_peers) if (kv.second.ip == want) { key = kv.first; break; }
    }
    if (key.empty()) return nullptr;
    lock_guard<mutex> lk(g_muxesMu);
    auto it = g_muxes.find(key);
    if (it != g_muxes.end()) return it->second;
    auto sendFn = [key](const vector<uint8_t>& f) {
        lock_guard<recursive_mutex> lk(g_peerMu);
        auto pit = g_peers.find(key);
        if (pit == g_peers.end()) return;
        vector<uint8_t> inner(f.size() + 1);
        inner[0] = INNER_STREAM;
        memcpy(&inner[1], f.data(), f.size());
        sendToPeerRouted(pit->second, TYPE_DATA, inner);
    };
    auto m = make_shared<Mux>(sendFn, dialLocal);
    g_muxes[key] = m;
    return m;
}

static void streamHandle(Peer& p, const uint8_t* f, size_t n) {
    lock_guard<mutex> lk(g_muxesMu);
    auto it = g_muxes.find(keyOf(p.id));
    if (it != g_muxes.end()) it->second->handle(f, n);
}

// Thread affinity and priority tuning is intentionally disabled.
// Default Windows scheduling avoids cross-thread I/O stalls.

static void udpLoop() {
    while (g_run) {
        char buf[65536];
        sockaddr_in from; int fl = sizeof(from);
        int n = recvfrom(g_udp, buf, sizeof(buf), 0, (sockaddr*)&from, &fl);
        if (n > 0) {
            g_rxPkts.fetch_add(1, memory_order_relaxed);
            handleUdpPacket((uint8_t*)buf, n, from);
        }
    }
}

// ---------------------------------------------------------------- 激进打洞
//
// 对称型 NAT（含运营商 CGNAT）按「目标地址+端口」独立分配外部端口：双方从
// 服务端拿到的都是"朝服务器方向"的映射，纯候选互打必然失败——包撞不上对方
// 的映射，回包也会被自己的 NAT 当成新连接丢掉。
//
// 纯 P2P 下只能把对端端口扫出来，并且双方同时扫：
//   1. 端口预测：家用/企业 NAT 常按 +1、+2 递增分配，围绕观测端口探测 ±16；
//   2. 随机扫描：其余配额在 1024..65535 均匀取样，双方同时扫描构成生日悖论，
//      端口撞上的概率随时间快速累积；
//   3. peer-reflexive 回包：PONG 必须回到包的来源地址（见 replyTo），
//      否则扫描方永远收不到确认。
// 带宽约 96 包/秒/对端（每包 ~40 字节），打满 40 秒后冷却 25 秒。
static const int SCAN_BATCH = 96;
static const int SCAN_PREDICT = 32;
static const uint64_t SCAN_IDLE_AFTER = 8000;
static const uint64_t SCAN_FIRST_GRACE = 6000; // 首次发现宽限期，覆盖开局高频打洞
static const uint64_t SCAN_RUN_FOR = 40000;
static const uint64_t SCAN_COOLDOWN = 25000;

// isPrivateV4 判断主机字节序地址是否属于私网/回环（这些候选不扫描）。
static bool isPrivateV4(uint32_t ip) {
    uint8_t b0 = uint8_t(ip >> 24), b1 = uint8_t((ip >> 16) & 255);
    return b0 == 10 || b0 == 127 || (b0 == 172 && b1 >= 16 && b1 <= 31) || (b0 == 192 && b1 == 168);
}

// predictPorts 生成一轮探测端口：先围绕观测端口做小步长预测，再随机补齐。
static vector<uint16_t> predictPorts(uint16_t base) {
    vector<uint16_t> out;
    out.reserve(SCAN_BATCH);
    for (int d = 1; d <= SCAN_PREDICT / 2; d++) {
        int up = int(base) + d, dn = int(base) - d;
        if (up <= 65535) out.push_back((uint16_t)up);
        if (dn >= 1024) out.push_back((uint16_t)dn);
    }
    static thread_local mt19937 rng((unsigned)GetTickCount64());
    uniform_int_distribution<int> dist(1024, 65535);
    while ((int)out.size() < SCAN_BATCH) out.push_back((uint16_t)dist(rng));
    return out;
}

// scanPeer 对长期打不通的对端做端口预测扫描（只针对公网候选）。
// snap 是 sendKeep 的锁外快照（用于封包），key 用于回写扫描窗口状态。
static void scanPeer(const string& key, Peer& snap, const vector<sockaddr_in>& cands) {
    if (!g_cfg.aggressivePunch) return;
    vector<sockaddr_in> pub;
    for (auto& c : cands) {
        if (!isPrivateV4(ntohl(c.sin_addr.S_un.S_addr))) pub.push_back(c);
    }
    if (pub.empty()) return; // 只有私网候选：局域网可达场景，扫描没有意义

    uint64_t now = GetTickCount64();
    int round = -1;
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        auto it = g_peers.find(key);
        if (it == g_peers.end()) return;
        Peer& p = it->second;
        uint64_t seen = aload(p.activeSeen);
        if (seen && now - seen < SCAN_IDLE_AFTER) return; // 双向链路正常，不扫
        // 首次发现后的宽限期内不扫：开局高频互打需要上行队列余量。
        // 对称 NAT 下双方 lastRecv 恒为 0、互相等待对方先发包，若以此为
        // 永久门槛则扫描永不启动。宽限期过后即便零回包也主动扫描，由
        // peer-reflexive 回包完成握手（与 Go 客户端一致）。
        uint64_t first = p.firstSeen ? p.firstSeen : now;
        if (!p.firstSeen) p.firstSeen = first;
        if (now - first < SCAN_FIRST_GRACE) return;
        uint64_t cycle = SCAN_RUN_FOR + SCAN_COOLDOWN;
        if (!p.scanStart || now - p.scanStart > cycle) {
            p.scanStart = now;
            p.scanRound = 0;
        }
        if (now - p.scanStart > SCAN_RUN_FOR) return; // 冷却中
        round = p.scanRound++;
    }
    if (round == 0) {
        printf("[peer %s] long time no direct link, start port-prediction scan (symmetric NAT)\n",
               hexEncode(snap.id, 8).c_str());
    }

    vector<uint8_t> ping(9);
    ping[0] = INNER_PING;
    uint64_t ts = nowUnixNano();
    for (int i = 7; i >= 0; i--) { ping[1 + i] = uint8_t(ts & 255); ts >>= 8; }
    vector<uint8_t> pkt;
    seal(snap, TYPE_DATA, ping, pkt);

    // 基线端口优先用对端最近一次打进来的真实源端口：它代表对端 NAT 刚分配
    // 出来的端口，围绕它做递增预测比围绕服务端记录的旧映射准得多。
    uint16_t base = ntohs(pub[0].sin_port);
    if (snap.lastPort >= 1024 && snap.lastPort <= 65535) base = (uint16_t)snap.lastPort;
    // 同一个加密包可复用到多个目标端口：UDP 目标地址不参与认证，
    // 对端按**来源地址**识别路径，这正是 peer-reflexive 的基础。
    auto ports = predictPorts(base);
    for (size_t i = 0; i < ports.size(); i++) {
        // 多个公网候选时按包轮换目标 IP，保证每条出口都能被扫到。
        sockaddr_in dst = pub[i % pub.size()];
        dst.sin_port = htons(ports[i]);
        udpSendSafe(dst, pkt.data(), (int)pkt.size());
    }
}

// sendKeep 返回是否所有在线节点都已直连。
//
// 原实现有两个会直接拖垮下载吞吐的问题：
// 1) 全程持有 g_peerMu，锁内向每个节点的全部候选（最多 16 个）群发 PUNCH+PING。
//    收包线程每包也要拿同一把锁，于是每 2 秒被堵一次；同时几百个 UDP 包在
//    几毫秒内灌进上行队列，本机发出的 TCP ACK 被排队/丢弃，对端反复降窗，
//    表现就是下载掉到几十 KB/s 后慢慢恢复。
// 2) 已直连节点仍把所有候选当目标发 PUNCH，纯属放大 16 倍的无用流量。
// 现在遵循 Go 版策略：已直连只往 active 发 KEEP；PING 仍覆盖全部候选用于
// 发现更优路径，但不再发 PUNCH，且发包在锁外完成。
static bool sendKeep() {
    vector<string> items = localEndpoints();
    items.push_back("fast=1");
    if (g_cfg.rawMode) items.push_back("raw=1");
    string keep = encodeKeep(items);
    vector<uint8_t> keepInner(1 + keep.size());
    keepInner[0] = INNER_KEEP;
    memcpy(&keepInner[1], keep.data(), keep.size());

    vector<uint8_t> ping(9);
    ping[0] = INNER_PING;
    uint64_t ts = nowUnixNano();
    for (int i = 7; i >= 0; i--) { ping[1 + i] = uint8_t(ts & 255); ts >>= 8; }

    struct PeerSnap {
        string key;
        Peer p;
        bool healthy = false;
    };
    vector<PeerSnap> snaps;
    bool allDirect = true;
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        uint64_t now = GetTickCount64();
        for (auto& kv : g_peers) {
            Peer& p = kv.second;
            // 与 Go 版一致：12 秒没有任何收发才判定直连超时，
            // 单边上传时收不到对端数据也不会被误判。
            bool has = aloadb(p.hasActive);
            uint64_t lr = aload(p.lastRecv), ls = aload(p.lastSend);
            if (has && now - max(lr, ls) >= 12000) {
                astoreb(p.hasActive, false); astore(p.activeKey, 0);
                printf("[peer %s] direct timeout, re-punching\n", hexEncode(p.id,8).c_str());
                has = false;
            }
            PeerSnap s;
            s.key = kv.first;
            s.p = p; // 快照后封包/发包全部在锁外；seq 只在本副本上递增
            s.healthy = has;
            if (aloadb(p.online) && !has) allDirect = false;
            snaps.push_back(std::move(s));
        }
    }

    vector<uint8_t> pkt, pp;
    for (auto& s : snaps) {
        Peer& p = s.p;
        if (s.healthy) {
            // 已直连：KEEP 只走 active，绝不再向历史候选发散。
            seal(p, TYPE_DATA, keepInner, pkt);
            udpSendSafe(addrFromKey(p.activeKey), pkt.data(), (int)pkt.size());
        } else {
            // 未直连：PUNCH 向全部候选打洞，让对端回包建立双向路径。
            seal(p, TYPE_PUNCH, keepInner, pkt);
            for (auto& c : p.cands) udpSendSafe(c, pkt.data(), (int)pkt.size());
            if (p.activeKey) udpSendSafe(addrFromKey(p.activeKey), pkt.data(), (int)pkt.size());
        }
        seal(p, TYPE_DATA, ping, pp);
        if (s.healthy) {
            // 已直连时 PING 也只发 active：老版本会对收到的 PING 做静态分数
            // 切换，向全部候选发 PING 会诱导对端把 active 切到不可达地址。
            udpSendSafe(addrFromKey(p.activeKey), pp.data(), (int)pp.size());
        } else {
            // 未直连才向全部候选发 PING，用 PONG 找出真正双向可达的路径。
            for (auto& c : p.cands) udpSendSafe(c, pp.data(), (int)pp.size());
            if (p.activeKey) udpSendSafe(addrFromKey(p.activeKey), pp.data(), (int)pp.size());
            // 记录本轮已探测：私网候选连续 PRIV_PROBE_TIMEOUT 无回包即降级，
            // 让真正可达的公网地址顶上来。
            {
                lock_guard<recursive_mutex> lk(g_peerMu);
                auto it = g_peers.find(s.key);
                if (it != g_peers.end()) {
                    uint64_t t = GetTickCount64();
                    for (auto& c : it->second.cands) noteProbeLocked(it->second, c, t);
                    if (it->second.activeKey) noteProbeLocked(it->second, addrFromKey(it->second.activeKey), t);
                }
            }
            // 传统候选全打不通时，对公网地址做端口预测扫描（对称 NAT 兜底）。
            scanPeer(s.key, s.p, s.p.cands);
        }

        if (s.healthy) {
            lock_guard<recursive_mutex> lk(g_peerMu);
            auto it = g_peers.find(s.key);
            if (it != g_peers.end()) astore(it->second.lastSend, GetTickCount64());
        }
    }
    return allDirect;
}

// sendDirected 在服务端下发的会合时隙对指定节点定向发包：用服务端刚观测到的
// 实时地址（而非可能过时/被过滤的本地候选），双方在同一时刻互打开 NAT 映射。
// 只有 at 已经到达（±1 秒容差）且本时隙未执行过时才发。
static void sendDirected() {
    int64_t nowSec = (int64_t)(nowUnixNano() / 1000000000ULL) + g_clockOffset.load(memory_order_relaxed);
    vector<DirectedHint> snap;
    {
        lock_guard<recursive_mutex> lk(g_hintMu);
        if (g_hints.empty()) return;
        int64_t at = 0;
        for (auto& h : g_hints) {
            if (h.at > at) at = h.at;
        }
        // 宽窗口：双方 sync/ticker 相位不同，卡精确秒会互相错过。
        if (at == 0 || nowSec < at - 4 || nowSec > at + 6 || g_lastDirectedAt == at) return;
        g_lastDirectedAt = at;
        snap = g_hints;
    }
    // 构造一次 keep/ping（与 sendKeep 同格式），对所有 hint 目标复用。
    vector<string> items = localEndpoints();
    items.push_back("fast=1");
    if (g_cfg.rawMode) items.push_back("raw=1");
    string keep = encodeKeep(items);
    vector<uint8_t> keepInner(1 + keep.size());
    keepInner[0] = INNER_KEEP;
    memcpy(&keepInner[1], keep.data(), keep.size());
    vector<uint8_t> ping(9);
    ping[0] = INNER_PING;
    uint64_t ts = nowUnixNano();
    for (int i = 7; i >= 0; i--) { ping[1 + i] = uint8_t(ts & 255); ts >>= 8; }

    for (auto& h : snap) {
        string key = keyOf(h.id);
        Peer pc;
        {
            lock_guard<recursive_mutex> lk(g_peerMu);
            auto it = g_peers.find(key);
            if (it == g_peers.end() || aloadb(it->second.hasActive)) continue;
            pc = it->second; // 快照，锁外封包
        }
        vector<uint8_t> pkt, pp;
        seal(pc, TYPE_PUNCH, keepInner, pkt);
        seal(pc, TYPE_DATA, ping, pp);
        // 持续 3 秒窗口，让双方发包自然重叠（对称 NAT 只需一瞬间同时在线）。
        for (int round = 0; round < 15; round++) {
            for (auto& ep : h.eps) {
                udpSendSafe(ep, pkt.data(), (int)pkt.size());
                udpSendSafe(ep, pp.data(), (int)pp.size());
            }
            Sleep(200);
        }
        printf("[punch] 定向打洞 %s -> %zu 个服务端地址，持续 15 轮\n", hexEncode(h.id, 8).c_str(), h.eps.size());
    }
}

static void punchLoop() {
    int fastTicks = 0;
    while (g_run) {
        sendDirected();
        bool allDirect = sendKeep();
        // 开局 8 轮 500ms 尽快收敛；之后全部直连降到 6 秒（与 Go 版一致），
        // 否则维持 1 秒——每轮同时做传统 punch 与一轮端口预测扫描。
        int delay = (++fastTicks <= 8) ? 500 : (allDirect ? 6000 : 1000);
        Sleep(delay);
    }
}

static string jsonEscape(const string& s) {
    string out;
    for (char c : s) {
        if (c == '"' || c == '\\') { out += '\\'; out += c; }
        else if (c == '\n') out += "\\n";
        else if (c == '\r') out += "\\r";
        else out += c;
    }
    return out;
}

static bool doRegister() {
    ostringstream body;
    body << "{\"id\":\"" << hexEncode(g_id.id,8) << "\",\"name\":\"" << jsonEscape(g_cfg.name)
         << "\",\"platform\":\"windows/amd64\",\"pubkey\":\"" << base64Encode(g_id.pub,32)
         << "\",\"udp_port\":" << g_cfg.listen << ",\"version\":\"" << CLIENT_VERSION << "\"}";
    string resp = httpPost(g_cfg.server, "/api/register", body.str(), g_cfg.secret, g_token);
    if (!g_token.empty() && resp.find("error") != string::npos) {
        g_token.clear();
        resp = httpPost(g_cfg.server, "/api/register", body.str(), g_cfg.secret, g_token);
    }
    JsonParser jp(resp); Json j = jp.parse();
    if (!j.str("error").empty()) {
        printf("[register] 失败: %s\n", j.str("error").c_str());
        return false;
    }
    g_token = j.str("token");
    if (!g_token.empty()) saveToken(g_token); // 持久化，重启后仍可证明节点所有权
    if (!j.str("ip").empty()) g_ip = j.str("ip");
    if (!j.str("cidr").empty()) g_cidr = j.str("cidr");
    updateVirtualNet();
    g_serverUdp = j.str("server_udp");
    printf("[register] token=%s ip=%s cidr=%s\n", g_token.c_str(), g_ip.c_str(), g_cidr.c_str());
    return !g_token.empty();
}

static void sendServerReg();

// Apply a heartbeat-server migration: re-join like a fresh install (secret,
// token and virtual IP), then drop all state bound to the old server.
static bool applyMigration(const string& target, int64_t seq) {
    string norm = normalizeServerAddr(target);
    if (norm.empty() || sameServerAddr(norm, g_cfg.server)) return false;
    if (seq > 0 && seq <= g_cfg.migrationSeq && sameServerAddr(norm, g_cfg.migrationServer)) return false;
    string joinBody = httpGetUrl("http://" + norm + "/api/join");
    JsonParser jp(joinBody); Json j = jp.parse();
    string secret = j.str("secret");
    if (secret.empty()) {
        printf("[migration] 无法从 %s 领取网络密钥，保持原服务器\n", norm.c_str());
        return false;
    }
    printf("[migration] 心跳服务器 %s -> %s，重新领取密钥与虚拟 IP\n", g_cfg.server.c_str(), norm.c_str());
    saveSetting("server", norm);
    saveSetting("secret", secret);
    saveSetting("token", "");
    saveSetting("migration_server", norm);
    if (seq > g_cfg.migrationSeq) saveSetting("migration_seq", to_string(seq));
    g_cfg.server = norm;
    g_cfg.secret = secret;
    g_cfg.token.clear();
    g_token.clear();
    g_cfg.migrationServer = norm;
    if (seq > g_cfg.migrationSeq) g_cfg.migrationSeq = seq;
    {
        lock_guard<recursive_mutex> lk(g_peerMu);
        g_peers.clear();
        g_prflx.clear();
        g_relayRoutes.clear();
    }
    {
        lock_guard<recursive_mutex> lk(g_hintMu);
        g_hints.clear();
    }
    g_serverUdp.clear();
    if (!doRegister()) {
        printf("[migration] 注册到新服务器失败\n");
        return false;
    }
    sendServerReg();
    printf("[migration] 已迁移到 %s，虚拟 IP %s\n", norm.c_str(), g_ip.c_str());
    return true;
}

static int g_syncFails = 0;
static uint64_t g_lastDiscoveryMs = 0;

// Fallback when the configured heartbeat server cannot be reached at all.
static void maybeDiscoverServer() {
    uint64_t now = GetTickCount64();
    if (g_lastDiscoveryMs && now - g_lastDiscoveryMs < 300000) return;
    g_lastDiscoveryMs = now;
    string addr = discoverServer();
    if (addr.empty()) {
        printf("[discover] 未能从发现页获取心跳服务器\n");
        return;
    }
    if (sameServerAddr(addr, g_cfg.server)) return;
    printf("[discover] 发现页返回心跳服务器 %s\n", addr.c_str());
    if (applyMigration(addr, 0)) g_syncFails = 0;
}

static void sendServerReg() {
    if (g_token.empty() || g_serverUdp.empty()) return;
    size_t c = g_serverUdp.find(':');
    if (c == string::npos) return;
    sockaddr_in addr = {};
    addr.sin_family = AF_INET;
    addr.sin_port = htons((unsigned short)atoi(g_serverUdp.substr(c+1).c_str()));
    addr.sin_addr.S_un.S_addr = inet_addr(g_serverUdp.substr(0,c).c_str());
    vector<uint8_t> p(4 + 8 + g_token.size());
    p[0]='L'; p[1]='Y'; p[2]='S'; p[3]=1;
    memcpy(&p[4], g_id.id, 8);
    memcpy(&p[12], g_token.data(), g_token.size());
    udpSendTo(addr, p.data(), p.size());
}

// applyNet 处理服务端下发的虚拟地址/网段变更，热更新网卡配置。
// 服务端可能重新分配 IP，若不同步改网卡，其他客户端仍按旧 IP 访问，表现为不通。
static void applyNet(const string& ip, const string& cidr) {
    bool changed = false;
    if (!ip.empty() && ip != g_ip) { g_ip = ip; changed = true; }
    if (!cidr.empty() && cidr != g_cidr) { g_cidr = cidr; updateVirtualNet(); changed = true; }
    if (!changed) return;
    size_t slash = g_cidr.find('/');
    int bits = slash == string::npos ? 16 : atoi(g_cidr.substr(slash + 1).c_str());
    uint32_t m = (bits > 0 && bits <= 32) ? htonl(~0u << (32 - bits)) : htonl(0xffff0000u);
    in_addr ia; ia.S_un.S_addr = m;
    string mask = inet_ntoa(ia);
    for (int i = 0; i < 6; i++) {
        string args = "interface ipv4 set address name=\"" + g_cfg.iface + "\" source=static address=" + g_ip + " mask=" + mask + " gateway=none";
        if (runHidden(netshPath(), args)) break;
        Sleep(300);
    }
    g_myIp = g_ip;
    printf("[sync] 虚拟网卡地址已更新为 %s/%s\n", g_ip.c_str(), g_cidr.c_str());
}

static void syncLoop() {
    int ticks = 0;
    while (g_run) {
        auto eps = localEndpoints();
        ostringstream ep;
        ep << "[";
        for (size_t i = 0; i < eps.size(); i++) { if (i) ep << ","; ep << "\"" << jsonEscape(eps[i]) << "\""; }
        ep << "]";
        // 上报当前在线但未直连的节点，服务端据此撮合双方在同一会合时隙互打。
        ostringstream unc;
        unc << "[";
        {
            lock_guard<recursive_mutex> lk(g_peerMu);
            bool firstUnc = true;
            for (auto& kv : g_peers) {
                Peer& p = kv.second;
                uint64_t confirmed = aload(p.confirmedRx);
                bool confirmedDirect = aloadb(p.hasActive) && confirmed
                    && (GetTickCount64() - confirmed) < CONFIRMED_RX_TIMEOUT_MS;
                if (aloadb(p.online) && !confirmedDirect) {
                    if (!firstUnc) unc << ",";
                    firstUnc = false;
                    unc << "\"" << hexEncode(p.id, 8) << "\"";
                }
            }
        }
        unc << "]";
        vector<string> prflx = prflxReports();
        ostringstream pfx;
        pfx << "[";
        for (size_t i = 0; i < prflx.size(); i++) {
            if (i) pfx << ",";
            pfx << "\"" << jsonEscape(prflx[i]) << "\"";
        }
        pfx << "]";
        ostringstream body;
        body << "{\"id\":\"" << hexEncode(g_id.id,8) << "\",\"token\":\"" << g_token
             << "\",\"name\":\"" << jsonEscape(g_cfg.name) << "\",\"platform\":\"windows\",\"version\":\"" << CLIENT_VERSION << "\",\"pubkey\":\""
             << base64Encode(g_id.pub,32) << "\",\"udp_port\":" << g_cfg.listen
             << ",\"local_endpoints\":" << ep.str() << ",\"unconnected\":" << unc.str()
             << ",\"prflx\":" << pfx.str() << "}";
        string resp = httpPost(g_cfg.server, "/api/sync", body.str(), g_cfg.secret, g_token);
        if (resp.empty()) {
            g_syncFails++;
            maybeDiscoverServer();
            Sleep(1000);
            continue;
        }
        JsonParser jp(resp); Json j = jp.parse();
        if (!j.str("error").empty()) {
            g_syncFails++;
            printf("[sync] %s, re-register\n", j.str("error").c_str());
            if (g_syncFails >= 3) maybeDiscoverServer();
            doRegister();
        } else {
            g_syncFails = 0;
            // 管理员下发的心跳服务器迁移：立即切换并重新初始化。
            if (j.has("migration")) {
                const Json& mg = j.get("migration");
                string target = mg.str("server");
                int64_t seq = (int64_t)mg.get("seq").num;
                if (!target.empty()) {
                    string norm = normalizeServerAddr(target);
                    if (norm.empty() || !sameServerAddr(norm, g_cfg.server)) {
                        if (applyMigration(target, seq)) {
                            Sleep(1000);
                            continue;
                        }
                    }
                }
            }
            applyNet(j.str("ip"), j.str("cidr"));
            g_serverUdp = j.str("server_udp");
            g_lastSync = isoNow();
            g_lastError.clear();
            // 用服务端 now 校准本机时钟：会合 at 是服务端 Unix 秒，本机时钟
            // 若偏差几秒就会错过打洞窗口（定向打洞时对面不开门）。
            if (j.has("now") && j.get("now").num > 0) {
                int64_t off = (int64_t)j.get("now").num - (int64_t)(nowUnixNano() / 1000000000ULL);
                g_clockOffset.store(off, memory_order_relaxed);
                if (off > 2 || off < -2) printf("[sync] 本机时钟与服务端相差 %lld 秒，会合已校准\n", (long long)off);
            }
            // 解析服务端下发的定向打洞任务（互相想连的节点对）。
            {
                lock_guard<recursive_mutex> lk(g_hintMu);
                g_hints.clear();
                if (j.has("punch_hints")) {
                    for (auto& jh : j.get("punch_hints").arr) {
                        DirectedHint h;
                        string tid = jh.str("target_id");
                        if (tid.size() != 16 || !hexDecode(tid, h.id, 8)) continue;
                        h.at = (int64_t)jh.get("at").num;
                        for (auto& je : jh.get("endpoints").arr) {
                            sockaddr_in a;
                            if (je.type == Json::Str && parseAddrPort(je.s, a)
                                && !isVirtualAddr(a.sin_addr.S_un.S_addr)
                                && !isOverlayAddr(a.sin_addr.S_un.S_addr)) {
                                h.eps.push_back(a);
                            }
                        }
                        if (!h.eps.empty()) g_hints.push_back(h);
                    }
                }
            }
            map<string, string> relays;
            if (j.has("relays")) {
                for (auto& kv : j.get("relays").obj) {
                    if (kv.first.size() == 16 && kv.second.type == Json::Str && kv.second.s.size() == 16) {
                        relays[kv.first] = kv.second.s;
                    }
                }
            }
            g_defaultServerRelay = j.boolean("default_server_relay", false);
            set<string> seen;
            lock_guard<recursive_mutex> lk(g_peerMu);
            g_relayRoutes.swap(relays);
            for (auto& jp2 : j.get("peers").arr) {
                string sid = jp2.str("id");
                uint8_t id[8];
                if (sid.size() != 16 || !hexDecode(sid, id, 8)) continue;
                if (memcmp(id, g_id.id, 8) == 0) continue;
                string key = keyOf(id);
                seen.insert(key);
                Peer& p = g_peers[key];
                if (!p.firstSeen) p.firstSeen = nowMs();
                memcpy(p.id, id, 8);
                uint8_t newPub[32] = {0};
                string pubStr = jp2.str("pubkey");
                if (pubStr.size() != 44 || !base64Decode(pubStr, newPub, 32)) continue;
                if (memcmp(newPub, p.pub, 32) != 0) {
                    memset(p.key, 0, 32); memset(p.fastKey, 0, 32); memset(p.mask, 0, 20);
                    p.rawOK = false; p.fastOK = false;
                    p.activeKey = 0; p.hasActive = false;
                    memcpy(p.pub, newPub, 32);
                }
                p.ip = ipToUint(jp2.str("ip"));
                p.name = jp2.str("name");
                p.platform = jp2.str("platform");
                astoreb(p.online, jp2.boolean("online"));
                if (!p.key[0]) deriveKey(p);
                // 只把在线节点的地址加入候选。服务端会为已离线但仍保留的节点
                // 下发历史 local_endpoints，这些地址往往是黑洞；它们的私网分数
                // 又高于公网观测地址，一旦被选为 active 就会导致"有 IP 但谁也
                // ping 不通"。在线节点自己会在 keep 包里带来有效地址。
                if (!aloadb(p.online)) continue;
                for (auto& je : jp2.get("endpoints").arr) {
                    sockaddr_in a;
                    if (je.type == Json::Str && parseAddrPort(je.s, a) && !isVirtualAddr(a.sin_addr.S_un.S_addr)
                        && !isOverlayAddr(a.sin_addr.S_un.S_addr)) {
                        bool exists = false;
                        for (auto& c : p.cands) if (c.sin_addr.S_un.S_addr == a.sin_addr.S_un.S_addr && c.sin_port == a.sin_port) { exists = true; break; }
                        if (!exists && p.cands.size() < 16) p.cands.push_back(a);
                    }
                }
            }
            for (auto it = g_peers.begin(); it != g_peers.end();) {
                if (!seen.count(it->first)) it = g_peers.erase(it); else ++it;
            }
        }
        // 每次 sync 都立刻向服务端 UDP 端口报到，否则对端要等下一次 10 秒
        // sync 才能拿到我的 endpoint，开局会凭空多出十秒不通。
        sendServerReg();
        // 第一波 punchLoop 跑在 sync 之前，当时还没有任何对端，等 2 秒太慢；
        // 首次拿到 peers 后立即补一轮 PUNCH/PING。
        if (ticks == 0) sendKeep();
        // 开局 5 次用 1 秒间隔加速收敛，之后恢复 10 秒低频轮询。
        Sleep(++ticks <= 5 ? 1000 : 10000);
    }
}

/* ---------- Wintun ---------- */
typedef WINTUN_ADAPTER_HANDLE (*CreateAdapterFn)(LPCWSTR, LPCWSTR, GUID*);
typedef WINTUN_ADAPTER_HANDLE (*OpenAdapterFn)(LPCWSTR);
typedef void (*CloseAdapterFn)(WINTUN_ADAPTER_HANDLE);
typedef WINTUN_SESSION_HANDLE (*StartSessionFn)(WINTUN_ADAPTER_HANDLE, DWORD);
typedef void (*EndSessionFn)(WINTUN_SESSION_HANDLE);
typedef BYTE* (*ReceivePacketFn)(WINTUN_SESSION_HANDLE, DWORD*, DWORD*);
typedef void (*ReleaseReceiveFn)(WINTUN_SESSION_HANDLE, BYTE*);
typedef BYTE* (*AllocateSendFn)(WINTUN_SESSION_HANDLE, DWORD);
typedef void (*SendPacketFn)(WINTUN_SESSION_HANDLE, BYTE*);
typedef HANDLE (*GetReadEventFn)(WINTUN_SESSION_HANDLE);

static HMODULE g_wintun = NULL;
static WINTUN_SESSION_HANDLE g_session = NULL;
static ReceivePacketFn fnReceive = NULL;
static ReleaseReceiveFn fnRelease = NULL;
static AllocateSendFn fnAllocate = NULL;
static SendPacketFn fnSend = NULL;
static GetReadEventFn fnReadEvent = NULL;

void tunWrite(const uint8_t* p, size_t n) {
    if (!fnAllocate || !fnSend || !g_session || n > 65535) { g_tunDrop.fetch_add(1, memory_order_relaxed); return; }
    BYTE* out = fnAllocate(g_session, (DWORD)n);
    if (!out) { g_tunDrop.fetch_add(1, memory_order_relaxed); return; } // 环形缓冲满：这里丢包会让对端 TCP 降窗
    memcpy(out, p, n);
    fnSend(g_session, out);
}

static bool initWintun() {
    g_wintun = LoadLibraryA("wintun.dll");
    if (!g_wintun) { printf("[tun] cannot load wintun.dll\n"); return false; }
    CreateAdapterFn create = (CreateAdapterFn)GetProcAddress(g_wintun, "WintunCreateAdapter");
    OpenAdapterFn open = (OpenAdapterFn)GetProcAddress(g_wintun, "WintunOpenAdapter");
    StartSessionFn start = (StartSessionFn)GetProcAddress(g_wintun, "WintunStartSession");
    fnReceive = (ReceivePacketFn)GetProcAddress(g_wintun, "WintunReceivePacket");
    fnRelease = (ReleaseReceiveFn)GetProcAddress(g_wintun, "WintunReleaseReceivePacket");
    fnAllocate = (AllocateSendFn)GetProcAddress(g_wintun, "WintunAllocateSendPacket");
    fnSend = (SendPacketFn)GetProcAddress(g_wintun, "WintunSendPacket");
    fnReadEvent = (GetReadEventFn)GetProcAddress(g_wintun, "WintunGetReadWaitEvent");
    if (!create || !open || !start || !fnReceive || !fnRelease || !fnAllocate || !fnSend || !fnReadEvent) return false;
    wstring name(g_cfg.iface.begin(), g_cfg.iface.end());
    WINTUN_ADAPTER_HANDLE adapter = create(name.c_str(), L"lynet", NULL);
    if (!adapter) adapter = open(name.c_str());
    if (!adapter) return false;
    g_session = start(adapter, 0x1000000);
    if (!g_session) return false;

    string mask = "255.255.0.0";
    {
        size_t slash = g_cidr.find('/');
        if (slash != string::npos) {
            int bits = atoi(g_cidr.substr(slash + 1).c_str());
            uint32_t m = bits ? htonl(~0u << (32 - bits)) : 0;
            mask = inet_ntoa(*(in_addr*)&m);
        }
    }
    // 刚创建适配器时 netsh 偶尔还查不到它；全新机器上 Wintun 首次装驱动更要等十几秒。
    // 必须确认地址真正配上，否则系统不会生成通往虚拟网段的路由，
    // 表现为"显示虚拟 IP 却访问不了其他客户端"。
    bool addrOK = false;
    uint32_t want = inet_addr(g_ip.c_str());
    for (int i = 0; i < 40; i++) {
        string args = "interface ipv4 set address name=\"" + g_cfg.iface + "\" source=static address=" + g_ip + " mask=" + mask + " gateway=none";
        runHidden(netshPath(), args);
        // 以读回结果为准：netsh 返回 0 也可能没真正生效
        if (adapterHasIPv4(g_cfg.iface, want)) { addrOK = true; break; }
        Sleep(500);
    }
    if (!addrOK) {
        printf("[tun] 严重: 网卡 %s 未能配置地址 %s（读回校验失败），虚拟网络将不可用\n", g_cfg.iface.c_str(), g_ip.c_str());
        printf("[tun] 请检查 Wintun 驱动是否安装成功（首次安装可能需要重启），或以管理员手动运行一次\n");
    }
    g_tunReady.store(addrOK);
    // 显式添加虚拟网段路由：gateway=none 时 Windows 一般会生成 on-link 路由，
    // 但全新网卡/异常路由表下可能缺失，显式加一条确保封包进入 Wintun。
    {
        size_t slash = g_cidr.find('/');
        string net = slash == string::npos ? "10.88.0.0/16" : g_cidr;
        if (slash != string::npos) {
            int bits = atoi(g_cidr.substr(slash + 1).c_str());
            in_addr na; na.S_un.S_addr = htonl(ntohl(inet_addr(g_cidr.substr(0, slash).c_str())) & (~0u << (32 - bits)));
            net = string(inet_ntoa(na)) + "/" + g_cidr.substr(slash + 1);
        }
        runHidden(netshPath(), "interface ipv4 add route " + net + " interface=\"" + g_cfg.iface + "\" metric=5 store=active");
    }
    // PowerShell 的 Set-NetIPInterface 更可靠，netsh 作为兜底；MTU 不一致会腰斩吞吐。
    int tunMtu = effectiveTunnelMtu();
    {
        char dir[MAX_PATH] = {0};
        GetWindowsDirectoryA(dir, MAX_PATH);
        string ps = string(dir) + "\\System32\\WindowsPowerShell\\v1.0\\powershell.exe";
        string expr = "Set-NetIPInterface -InterfaceAlias '" + g_cfg.iface + "' -NlMtuBytes " + to_string(tunMtu) + " -ErrorAction Stop";
        if (!runHidden(ps, "-NoProfile -NonInteractive -Command \"" + expr + "\""))
            runHidden(netshPath(), "interface ipv4 set subinterface \"" + g_cfg.iface + "\" mtu=" + to_string(tunMtu) + " store=persistent");
    }
    setHighMetric(g_cfg.iface);
    printf("[tun] %s %s/%s mtu=%d(phys=%u) metric=9999\n", g_cfg.iface.c_str(), g_ip.c_str(), mask.c_str(), tunMtu, primaryPhysicalMtu());
    return true;
}

static void processTunPacket(const BYTE* pkt, DWORD size) {
    if (isLoopedTunnelPacket(pkt, size)) {
        g_loopDrop++;
    } else if (size >= 20 && (pkt[0] >> 4) == 4 && !blockedIPv4(pkt, size)) {
        uint32_t dst;
        memcpy(&dst, pkt + 16, 4);
        Peer* target = NULL;
        {
            // 只在"按目的 IP 找 Peer"这一步持锁，拿到稳定指针后立即释放。
            lock_guard<recursive_mutex> lk(g_peerMu);
            for (auto& kv : g_peers) if (kv.second.ip == dst) { target = &kv.second; break; }
        }
        if (target) {
            static thread_local vector<uint8_t> inner;
            inner.resize(size + 1);
            inner[0] = INNER_IP;
            memcpy(&inner[1], pkt, size);
            // sendToPeer 已改为无锁，lastSend 原子写，整段发包不再持全局锁。
            sendToPeerRouted(*target, TYPE_DATA, inner);
            astore(target->lastSend, GetTickCount64());
        }
    }
}

static void tunLoop() {
    HANDLE ev = fnReadEvent(g_session);
    while (g_run) {
        bool any = false;
        // 突发负载下先连续排空环形队列（Wintun 官方建议），避免每包一次内核等待。
        for (int i = 0; i < 64; i++) {
            DWORD size = 0;
            BYTE* pkt = fnReceive(g_session, &size, NULL);
            if (!pkt) break;
            any = true;
            processTunPacket(pkt, size);
            fnRelease(g_session, pkt);
        }
        if (any) continue;
        ResetEvent(ev);
        // 闭合"清事件与包到达之间"的竞态窗口：清完后再取一次，
        // 否则包已在队列里却仍要等满 50ms，ACK 延迟会拖垮对端拥塞窗口。
        DWORD size = 0;
        BYTE* pkt = fnReceive(g_session, &size, NULL);
        if (pkt) {
            processTunPacket(pkt, size);
            fnRelease(g_session, pkt);
            continue;
        }
        WaitForSingleObject(ev, 50);
    }
}

static string endpointString(const sockaddr_in& a) {
    char buf[64];
    snprintf(buf, sizeof(buf), "%s:%d", inet_ntoa(a.sin_addr), ntohs(a.sin_port));
    return buf;
}

static string jsonEscCtl(const string& s) {
    string o;
    for (char c : s) {
        if (c == '"' || c == '\\') { o += '\\'; o += c; }
        else if (c == '\n') o += "\\n";
        else if (c == '\r') o += "\\r";
        else o += c;
    }
    return o;
}

string statusJson() {
    ostringstream o;
    o << "{\"updated\":\"" << jsonEscCtl(g_lastSync) << "\",\"node_id\":\"" << hexEncode(g_id.id,8)
      << "\",\"name\":\"" << jsonEscCtl(g_cfg.name) << "\",\"virtual_ip\":\"" << g_ip
      << "\",\"cidr\":\"" << g_cidr << "\",\"mode\":\"" << g_cfg.mode
      << "\",\"server\":\"" << jsonEscCtl(g_cfg.server) << "\",\"server_connected\":"
      << (g_token.empty() ? "false" : "true") << ",\"last_sync\":\"" << jsonEscCtl(g_lastSync)
      << "\",\"last_error\":\"" << jsonEscCtl(g_lastError) << "\",\"peers\":[";
    lock_guard<recursive_mutex> lk(g_peerMu);
    bool first = true;
    for (auto& kv : g_peers) {
        Peer& p = kv.second;
        if (!first) o << ",";
        first = false;
        char ipbuf[64];
        struct in_addr ia; ia.S_un.S_addr = p.ip;
        inet_ntop(AF_INET, &ia, ipbuf, sizeof(ipbuf));
        uint64_t seen = aload(p.lastRecv);
        bool fresh = aloadb(p.hasActive) && seen && (nowMs() - seen) < 15000;
        o << "{\"id\":\"" << hexEncode(p.id,8) << "\",\"name\":\"" << jsonEscCtl(p.name)
          << "\",\"ip\":\"" << ipbuf << "\",\"platform\":\"" << jsonEscCtl(p.platform) << "\",\"direct\":"
          << (fresh ? "true" : "false")
          << ",\"endpoint\":\""
          << (aload(p.activeKey) ? jsonEscCtl(endpointString(addrFromKey(aload(p.activeKey)))) : "") << "\",\"rtt_ms\":" << aload(p.rttMs)
          << ",\"last_recv\":\"" << (seen ? jsonEscCtl(isoNowFrom(seen)) : "") << "\",\"online\":" << (aloadb(p.online) ? "true" : "false") << "}";
    }
    o << "],\"tun_ready\":" << (g_tunReady.load() ? "true" : "false")
      << ",\"loop_drop\":" << g_loopDrop.load() << ",\"virtual_drop\":" << g_virtualDrop.load()
      << ",\"rx_pkts\":" << g_rxPkts.load() << ",\"tx_pkts\":" << g_txPkts.load()
      << ",\"udp_drop\":" << g_udpDrop.load() << ",\"tun_drop\":" << g_tunDrop.load()
      << ",\"local_nets\":" << g_localNets.size()
      << "}";
    return o.str();
}

static void printStatusCli(bool peersOnly) {
    string j = httpGetCtl("/ctl/status");
    if (j.empty()) {
        string path = dataDir() + "\\status.json";
        readFile(path, j);
    }
    if (j.empty()) { printf("lynet is not running\n"); return; }
    JsonParser jp(j);
    Json st = jp.parse();
    if (peersOnly) {
        printf("%-18s %-14s %-16s %-6s %-8s %s\n", "名称", "虚拟IP", "平台", "直连", "RTT", "对端地址");
        for (auto& p : st.get("peers").arr) {
            string rtt = p.integer("rtt_ms") ? to_string(p.integer("rtt_ms")) + "ms" : string("-");
            string ep = p.str("endpoint").empty() ? string("-") : p.str("endpoint");
            printf("%-18s %-14s %-16s %-6s %-8s %s\n", p.str("name").c_str(), p.str("ip").c_str(),
                   p.str("platform").c_str(), p.boolean("direct") ? "是" : "否", rtt.c_str(), ep.c_str());
        }
    } else {
        printf("节点名称   : %s\n虚拟 IP    : %s\n运行模式   : %s\n服务器     : %s\n在线对端   : %zu\n",
               st.str("name").c_str(), st.str("virtual_ip").c_str(), st.str("mode").c_str(),
               st.str("server").c_str(), st.get("peers").arr.size());
        if (st.has("tun_ready"))
            printf("网卡就绪   : %s\n", st.boolean("tun_ready") ? "是" : "否（虚拟网络不可用，请检查 Wintun 驱动）");
    }
}

static bool startDetached() {
    char exe[MAX_PATH] = {0};
    GetModuleFileNameA(NULL, exe, MAX_PATH);
    STARTUPINFOA si = {}; si.cb = sizeof(si); si.dwFlags = STARTF_USESHOWWINDOW; si.wShowWindow = SW_HIDE;
    PROCESS_INFORMATION pi = {};
    string cmd = string("\"") + exe + "\" run";
    BOOL ok = CreateProcessA(NULL, (LPSTR)cmd.data(), NULL, NULL, FALSE,
                             DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP, NULL, NULL, &si, &pi);
    if (ok) { CloseHandle(pi.hThread); CloseHandle(pi.hProcess); }
    return ok != FALSE;
}

static int cliMain(int argc, char** argv) {
    if (argc < 2 || !strcmp(argv[1], "run") || !strcmp(argv[1], "daemon")) return 2;
    string cmd = argv[1];
    if (cmd == "version" || cmd == "-v" || cmd == "--version") { printf("lynet-cpp %s (windows/amd64)\n", CLIENT_VERSION.c_str()); return 0; }
    if (cmd == "help" || cmd == "-h" || cmd == "--help") {
        printf("用法: lynet-cpp [run|start|stop|restart|status|peers|ip|version|help]\n");
        return 0;
    }
    if (cmd == "status" || cmd == "st") { printStatusCli(false); return 0; }
    if (cmd == "peers" || cmd == "ls") { printStatusCli(true); return 0; }
    if (cmd == "diag") {
        // 诊断：打印本机各候选目标下，UDP socket（含 IP_UNICAST_IF 绑定）实际选源 IP。
        WSADATA wsa; WSAStartup(MAKEWORD(2,2), &wsa);
        g_cfg = loadConfig();
        uint32_t idx = primaryPhysicalIfIndex();
        printf("cfg.iface=%s cfg.listen=%d physicalIfIndex=%u\n", g_cfg.iface.c_str(), g_cfg.listen, idx);
        SOCKET s = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
        sockaddr_in bindAddr; memset(&bindAddr,0,sizeof(bindAddr));
        bindAddr.sin_family = AF_INET; bindAddr.sin_addr.S_un.S_addr = htonl(INADDR_ANY); bindAddr.sin_port = htons(0);
        bind(s,(sockaddr*)&bindAddr,sizeof(bindAddr));
        if (idx) { uint32_t v = htonl(idx); setsockopt(s, IPPROTO_IP, IP_UNICAST_IF, (const char*)&v, sizeof(v)); }
        const char* targets[] = {"47.108.48.69","192.168.2.40","192.168.2.1","10.88.0.2"};
        for (auto t : targets) {
            sockaddr_in sa; memset(&sa,0,sizeof(sa));
            sa.sin_family = AF_INET; sa.sin_port = htons(7789);
            inet_pton(AF_INET, t, &sa.sin_addr);
            connect(s,(sockaddr*)&sa,sizeof(sa));
            sockaddr_in local; int len=sizeof(local);
            getsockname(s,(sockaddr*)&local,&len);
            char src[64]; inet_ntop(AF_INET,&local.sin_addr,src,sizeof(src));
            printf("  -> %-16s src=%s:%d\n", t, src, ntohs(local.sin_port));
            // 断开以便下次 connect 重新选路
            sockaddr_in un; memset(&un,0,sizeof(un)); un.sin_family=AF_UNSPEC;
            connect(s,(sockaddr*)&un,sizeof(un));
        }
        closesocket(s);
        return 0;
    }
    if (cmd == "ip" || cmd == "myip") {
        string j = httpGetCtl("/ctl/status");
        if (j.empty()) { string p = dataDir() + "\\status.json"; readFile(p, j); }
        JsonParser jp(j); Json st = jp.parse();
        if (st.str("virtual_ip").empty()) return 1;
        printf("%s\n", st.str("virtual_ip").c_str());
        return 0;
    }
    if (cmd == "stop") { printf(httpPostCtl("/ctl/stop") ? "已发送停止命令\n" : "lynet 未运行\n"); return 0; }
    if (cmd == "start") { printf(startDetached() ? "已启动\n" : "启动失败\n"); return 0; }
    if (cmd == "restart") {
        httpPostCtl("/ctl/stop");
        // 旧进程的 syncLoop/punchLoop 有 6~10 秒不可中断 Sleep，500ms 后
        // 新进程必然 bind 失败；轮询最多 13 秒等端口释放。
        for (int i = 0; i < 65; i++) {
            SOCKET t = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
            sockaddr_in ta = {};
            ta.sin_family = AF_INET; ta.sin_port = htons((unsigned short)g_cfg.listen);
            ta.sin_addr.S_un.S_addr = inet_addr("127.0.0.1");
            int r = bind(t, (sockaddr*)&ta, sizeof(ta));
            closesocket(t);
            if (r == 0) break;
            Sleep(200);
        }
        printf(startDetached() ? "已重启\n" : "启动失败\n");
        return 0;
    }
    printf("未知命令: %s\n", cmd.c_str());
    return 1;
}

int main() {
    initFastNonce();
    // 客户端日志与 status/peers 输出均为 UTF-8；Windows 控制台默认 GBK，
    // 不切换代码页就会显示成"鑺傜偣鍚嶇О"这类乱码。
    SetConsoleOutputCP(65001);
    setvbuf(stdout, NULL, _IONBF, 0);
    { int cr = cliMain(__argc, __argv); if (cr != 2) return cr == 1 ? 1 : 0; }
    WSADATA wsa;
    WSAStartup(MAKEWORD(2, 2), &wsa);
    g_cfg = loadConfig();
    g_token = g_cfg.token; // 加载持久化的节点令牌，避免重启后被服务端 403 拒绝
    if (!g_cfg.cidr.empty()) g_cidr = g_cfg.cidr;
    updateVirtualNet();
    g_id = loadIdentity();
    printf("[init] id=%s name=%s server=%s\n", hexEncode(g_id.id,8).c_str(), g_cfg.name.c_str(), g_cfg.server.c_str());

    g_udp = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
    sockaddr_in addr = {};
    addr.sin_family = AF_INET;
    addr.sin_port = htons((unsigned short)g_cfg.listen);
    addr.sin_addr.S_un.S_addr = INADDR_ANY;
    if (bind(g_udp, (sockaddr*)&addr, sizeof(addr)) < 0) { printf("[udp] bind failed %d\n", WSAGetLastError()); return 1; }
    // Windows UDP 默认缓冲区偏小，高速隧道下容易丢包，TCP 会反复降窗、速度爬不上来。
    // 与 Go 版保持一致用 16MB：按 1400 字节报文计可吸收约 0.14 秒的调度/锁延迟尖峰。
    int sockBuf = 16 * 1024 * 1024;
    setsockopt(g_udp, SOL_SOCKET, SO_RCVBUF, (const char*)&sockBuf, sizeof(sockBuf));
    setsockopt(g_udp, SOL_SOCKET, SO_SNDBUF, (const char*)&sockBuf, sizeof(sockBuf));
    DWORD tv = 100;
    setsockopt(g_udp, SOL_SOCKET, SO_RCVTIMEO, (char*)&tv, sizeof(tv));
    bindOutboundInterface();

    // 必须先拿到服务端分配的虚拟 IP 再配置网卡。注册失败时绝不能用代码里的
    // 默认 10.88.0.7 顶上——那样多个节点会撞同一个 IP，互相访问不了。
    bool registered = false;
    int regFails = 0;
    for (int i = 0; i < 6; i++) {
        if (doRegister()) { registered = true; break; }
        // Try the public discovery page early: if the old heartbeat server is
        // gone, the migration push can never reach this client.
        if (++regFails >= 2) { maybeDiscoverServer(); regFails = 0; }
        printf("[register] 注册失败，2 秒后重试 (%d/6)，请检查服务器地址/密钥/网络\n", i + 1);
        Sleep(2000);
    }
    if (!registered) {
        printf("[register] 无法向 %s 注册，退出（计划任务会自动重启）\n", g_cfg.server.c_str());
        return 1;
    }
    g_myIp = g_ip;
    g_proxySocks = g_cfg.socks;
    g_proxyForwards = g_cfg.forwards;
    if (g_cfg.mode == "proxy") {
        printf("[mode] proxy, socks=%s forwards=%zu\n", g_cfg.socks.c_str(), g_cfg.forwards.size());
        startProxy();
    }

    // 注册拿到 token/server_udp 后立刻报到：原来要等 sync 的偶数 tick（10 秒），
    // 这期间对端根本不知道我的 UDP endpoint，是开局最明显的十秒空窗。
    sendServerReg();

    // 网卡初始化（全新机器首次装 Wintun 驱动时读回校验可能要十几秒）与信令、
    // 打洞并行：注册已完成，sync/punch 都不依赖网卡就绪，不必再串行等待。
    thread tTun([&]() {
        if (g_cfg.mode == "proxy") { while (g_run) Sleep(1000); return; }
        if (!initWintun()) {
            printf("[tun] init failed\n");
            g_exitCode = 1;
            g_run = false;
            return;
        }
        tunLoop();
    });
    thread tUdp(udpLoop);
    thread tSync(syncLoop);
    thread tPunch(punchLoop);
    startCtl();
    tUdp.join(); tTun.join(); tSync.join(); tPunch.join();
    return g_exitCode.load();
}
