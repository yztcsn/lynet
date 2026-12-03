#include "ctl.h"
#include <winsock2.h>
#include <ws2tcpip.h>
#include <winhttp.h>
#include <bcrypt.h>
#include <atomic>
#include <cstdio>
#include <cstring>
#include <ctime>
#include <cstdlib>
#include <fstream>

#include <sstream>
#include <thread>

#pragma comment(lib, "ws2_32.lib")
#pragma comment(lib, "winhttp.lib")

extern std::atomic<bool> g_run;

struct PeerInfoCtl {
    std::string id, name, ip, platform, endpoint, lastRecv;
    bool direct = false, online = false;
    uint64_t rttMs = 0;
};

static std::string jsonEsc(const std::string& s) {
    std::string o;
    for (char c : s) {
        if (c == '"' || c == '\\') { o += '\\'; o += c; }
        else if (c == '\n') o += "\\n";
        else if (c == '\r') o += "\\r";
        else o += c;
    }
    return o;
}

static std::string nowIso() {
    time_t t = time(NULL);
    struct tm tm;
    localtime_s(&tm, &t);
    char buf[64];
    strftime(buf, sizeof(buf), "%Y-%m-%dT%H:%M:%S", &tm);
    return buf;
}

static std::string ctlDataDir() {
    const char* pd = getenv("ProgramData");
    return pd ? std::string(pd) + "\\lynet" : std::string("C:\\ProgramData\\lynet");
}

void writeStatus() {
    std::string path = ctlDataDir() + "\\status.json";
    std::string tmp = path + ".tmp";
    std::ofstream f(tmp, std::ios::binary | std::ios::trunc);
    f << statusJson() << "\n";
    f.close();
    MoveFileExA(tmp.c_str(), path.c_str(), MOVEFILE_REPLACE_EXISTING);
}

static void ctlThread() {
    SOCKET s = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    sockaddr_in a = {};
    a.sin_family = AF_INET;
    a.sin_port = htons(11079);
    a.sin_addr.S_un.S_addr = inet_addr("127.0.0.1");
    if (bind(s, (sockaddr*)&a, sizeof(a)) < 0 || listen(s, 8) < 0) return;
    while (g_run) {
        SOCKET c = accept(s, NULL, NULL);
        if (c == INVALID_SOCKET) break;
        char buf[8192];
        int n = recv(c, buf, sizeof(buf) - 1, 0);
        if (n <= 0) { closesocket(c); continue; }
        buf[n] = 0;
        std::string req(buf);
        std::string body;
        const char* ct = "Content-Type: application/json\r\n";
        if (req.find("GET /ctl/ping") == 0) body = "{\"ok\":true}";
        else if (req.find("GET /ctl/status") == 0) body = statusJson();
        else if (req.find("POST /ctl/stop") == 0) {
            body = "{\"ok\":true}";
            std::thread([]() { Sleep(150); g_run = false; }).detach();
        } else {
            std::string r = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n";
            send(c, r.data(), int(r.size()), 0);
            closesocket(c);
            continue;
        }
        std::ostringstream h;
        h << "HTTP/1.1 200 OK\r\n" << ct << "Content-Length: " << body.size() << "\r\nConnection: close\r\n\r\n" << body;
        send(c, h.str().data(), int(h.str().size()), 0);
        closesocket(c);
    }
}

void startCtl() {
    std::thread(ctlThread).detach();
    std::thread([]() { while (g_run) { Sleep(5000); writeStatus(); } }).detach();
}

std::string httpGetCtl(const std::string& path) {
    HINTERNET sess = WinHttpOpen(L"lynet-ctl", WINHTTP_ACCESS_TYPE_NO_PROXY, WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
    if (!sess) return "";
    HINTERNET conn = WinHttpConnect(sess, L"127.0.0.1", 11079, 0);
    if (!conn) { WinHttpCloseHandle(sess); return ""; }
    std::wstring wp(path.begin(), path.end());
    HINTERNET req = WinHttpOpenRequest(conn, L"GET", wp.c_str(), NULL, WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES, 0);
    if (!req) { WinHttpCloseHandle(conn); WinHttpCloseHandle(sess); return ""; }
    WinHttpSendRequest(req, NULL, 0, NULL, 0, 0, 0);
    WinHttpReceiveResponse(req, NULL);
    std::string out;
    char buf[8192]; DWORD got = 0;
    while (WinHttpReadData(req, buf, sizeof(buf), &got) && got) out.append(buf, got);
    WinHttpCloseHandle(req); WinHttpCloseHandle(conn); WinHttpCloseHandle(sess);
    return out;
}

bool httpPostCtl(const std::string& path) {
    HINTERNET sess = WinHttpOpen(L"lynet-ctl", WINHTTP_ACCESS_TYPE_NO_PROXY, WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
    if (!sess) return false;
    HINTERNET conn = WinHttpConnect(sess, L"127.0.0.1", 11079, 0);
    if (!conn) { WinHttpCloseHandle(sess); return false; }
    std::wstring wp(path.begin(), path.end());
    HINTERNET req = WinHttpOpenRequest(conn, L"POST", wp.c_str(), NULL, WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES, 0);
    if (!req) { WinHttpCloseHandle(conn); WinHttpCloseHandle(sess); return false; }
    BOOL ok = WinHttpSendRequest(req, NULL, 0, NULL, 0, 0, 0);
    if (ok) { WinHttpReceiveResponse(req, NULL); }
    WinHttpCloseHandle(req); WinHttpCloseHandle(conn); WinHttpCloseHandle(sess);
    return ok != FALSE;
}
