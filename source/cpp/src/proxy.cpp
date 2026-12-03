#include "proxy.h"
#include "stream.h"
#include <winsock2.h>
#include <ws2tcpip.h>
#include <cstdio>
#include <cstring>
#include <mutex>
#include <thread>
using namespace std;
#include <map>

// 这些由 main.cpp 提供
extern std::string g_proxySocks;
extern std::vector<std::string> g_proxyForwards;
extern std::string g_myIp;
extern std::mutex g_muxesMu;
extern std::map<std::string, std::shared_ptr<Mux>> g_muxes;
extern std::shared_ptr<Mux> muxForIp(const std::string& ip);

static bool recvExact(SOCKET s, uint8_t* p, int n) {
    int off = 0;
    while (off < n) {
        int r = recv(s, (char*)p + off, n - off, 0);
        if (r <= 0) return false;
        off += r;
    }
    return true;
}

static void sendReply(SOCKET s, uint8_t rep) {
    uint8_t r[10] = {5, rep, 0, 1, 0, 0, 0, 0, 0, 0};
    send(s, (char*)r, 10, 0);
}

static void pumpWithStream(SOCKET local, std::shared_ptr<Stream> st) {
    if (!st) { closesocket(local); return; }
    st->pump(local);
}

static void handleSocks(SOCKET c) {
    uint8_t h[2];
    if (!recvExact(c, h, 2) || h[0] != 5) { closesocket(c); return; }
    std::vector<uint8_t> methods(h[1] ? h[1] : 1);
    recvExact(c, methods.data(), int(methods.size()));
    uint8_t ok[2] = {5, 0};
    send(c, (char*)ok, 2, 0);
    uint8_t req[4];
    if (!recvExact(c, req, 4) || req[0] != 5 || req[1] != 1) {
        sendReply(c, 7); closesocket(c); return;
    }
    std::string ip;
    uint16_t port = 0;
    if (req[3] == 1) {
        uint8_t b[4];
        if (!recvExact(c, b, 4)) { closesocket(c); return; }
        char buf[32]; snprintf(buf, sizeof(buf), "%u.%u.%u.%u", b[0], b[1], b[2], b[3]);
        ip = buf;
    } else if (req[3] == 3) {
        uint8_t l = 0;
        if (!recvExact(c, &l, 1)) { closesocket(c); return; }
        std::vector<uint8_t> host(l + 1, 0);
        if (!recvExact(c, host.data(), l)) { closesocket(c); return; }
        addrinfo hints = {}, *res = NULL;
        hints.ai_family = AF_INET; hints.ai_socktype = SOCK_STREAM;
        if (getaddrinfo((char*)host.data(), NULL, &hints, &res) != 0 || !res) {
            sendReply(c, 4); closesocket(c); return;
        }
        char buf[32];
        snprintf(buf, sizeof(buf), "%u.%u.%u.%u",
                 (uint8_t)((sockaddr_in*)res->ai_addr)->sin_addr.S_un.S_addr,
                 (uint8_t)(((sockaddr_in*)res->ai_addr)->sin_addr.S_un.S_addr >> 8),
                 (uint8_t)(((sockaddr_in*)res->ai_addr)->sin_addr.S_un.S_addr >> 16),
                 (uint8_t)(((sockaddr_in*)res->ai_addr)->sin_addr.S_un.S_addr >> 24));
        ip = buf;
        freeaddrinfo(res);
    } else {
        sendReply(c, 8); closesocket(c); return;
    }
    uint8_t pb[2];
    if (!recvExact(c, pb, 2)) { closesocket(c); return; }
    port = (uint16_t((uint16_t(pb[0]) << 8) | pb[1]));
    auto mux = muxForIp(ip);
    if (!mux) { sendReply(c, 4); closesocket(c); return; }
    auto st = mux->open(ip, port);
    if (!st) { sendReply(c, 4); closesocket(c); return; }
    sendReply(c, 0);
    pumpWithStream(c, st);
}

static void serveSocks() {
    if (g_proxySocks.empty() || g_proxySocks == "off") return;
    size_t colon = g_proxySocks.find(':');
    if (colon == string::npos) return;
    SOCKET s = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    sockaddr_in a = {};
    a.sin_family = AF_INET;
    a.sin_port = htons(uint16_t(atoi(g_proxySocks.substr(colon + 1).c_str())));
    a.sin_addr.S_un.S_addr = inet_addr(g_proxySocks.substr(0, colon).c_str());
    if (bind(s, (sockaddr*)&a, sizeof(a)) < 0 || listen(s, 32) < 0) { printf("[socks] bind/listen failed\n"); return; }
    printf("[socks] listening on %s\n", g_proxySocks.c_str());
    while (true) {
        SOCKET c = accept(s, NULL, NULL);
        if (c == INVALID_SOCKET) break;
        std::thread(handleSocks, c).detach();
    }
}

static void serveForward(const std::string& spec) {
    size_t eq = spec.find('=');
    if (eq == string::npos) return;
    std::string listenAddr = spec.substr(0, eq), target = spec.substr(eq + 1);
    if (listenAddr.find(':') == string::npos) listenAddr = "127.0.0.1:" + listenAddr;
    size_t lc = listenAddr.find(':'), tc = target.find(':');
    if (lc == string::npos || tc == string::npos) return;
    SOCKET s = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    sockaddr_in a = {};
    a.sin_family = AF_INET;
    a.sin_port = htons(uint16_t(atoi(listenAddr.substr(lc + 1).c_str())));
    a.sin_addr.S_un.S_addr = inet_addr(listenAddr.substr(0, lc).c_str());
    if (bind(s, (sockaddr*)&a, sizeof(a)) < 0 || listen(s, 32) < 0) { printf("[forward] %s failed\n", spec.c_str()); return; }
    std::string tip = target.substr(0, tc);
    uint16_t tport = uint16_t(atoi(target.substr(tc + 1).c_str()));
    printf("[forward] %s -> %s\n", listenAddr.c_str(), target.c_str());
    while (true) {
        SOCKET c = accept(s, NULL, NULL);
        if (c == INVALID_SOCKET) break;
        std::thread([c, tip, tport]() {
            auto mux = muxForIp(tip);
            if (!mux) { closesocket(c); return; }
            auto st = mux->open(tip, tport);
            if (!st) { closesocket(c); return; }
            pumpWithStream(c, st);
        }).detach();
    }
}

SOCKET dialLocal(const std::string& ip, uint16_t port) {
    SOCKET s = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    sockaddr_in a = {};
    a.sin_family = AF_INET; a.sin_port = htons(port);
    a.sin_addr.S_un.S_addr = inet_addr(ip.c_str());
    u_long mode = 1;
    ioctlsocket(s, FIONBIO, &mode);
    int rc = connect(s, (sockaddr*)&a, sizeof(a));
    if (rc < 0 && WSAGetLastError() != WSAEWOULDBLOCK) { closesocket(s); return INVALID_SOCKET; }
    fd_set w{}, e{};
    FD_ZERO(&w); FD_ZERO(&e); FD_SET(s, &w); FD_SET(s, &e);
    timeval tv = {10, 0};
    if (select(0, NULL, &w, &e, &tv) <= 0 || FD_ISSET(s, &e)) { closesocket(s); return INVALID_SOCKET; }
    mode = 0; ioctlsocket(s, FIONBIO, &mode);
    return s;
}

SOCKET dialTunnel(const std::string& ip, uint16_t port) {
    if (ip == g_myIp || ip == "127.0.0.1") return dialLocal("127.0.0.1", port);
    auto mux = muxForIp(ip);
    if (!mux) return INVALID_SOCKET;
    auto st = mux->open(ip, port);
    if (!st) return INVALID_SOCKET;
    st->closeWrite();
    return INVALID_SOCKET;
}

void startProxy() {
    std::thread(serveSocks).detach();
    for (auto& f : g_proxyForwards) std::thread(serveForward, f).detach();
}
