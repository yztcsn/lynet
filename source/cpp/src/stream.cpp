#include "stream.h"
#include <algorithm>
#include <chrono>
#include <cstring>
#include <thread>
#include <cstdio>

static void put32(std::vector<uint8_t>& v, uint32_t x) {
    v.push_back(uint8_t(x >> 24)); v.push_back(uint8_t(x >> 16));
    v.push_back(uint8_t(x >> 8)); v.push_back(uint8_t(x));
}
static uint32_t get32(const uint8_t* p) {
    return (uint32_t(p[0]) << 24) | (uint32_t(p[1]) << 16) | (uint32_t(p[2]) << 8) | p[3];
}
static void put16(std::vector<uint8_t>& v, uint16_t x) { v.push_back(uint8_t(x >> 8)); v.push_back(uint8_t(x)); }
static uint16_t get16(const uint8_t* p) { return uint16_t((uint16_t(p[0]) << 8) | p[1]); }

static uint64_t nowMs() { return GetTickCount64(); }

Stream::Stream(std::function<void(const std::vector<uint8_t>&)> send, uint32_t streamId)
    : send_(std::move(send)), id(streamId), lastActivity_(nowMs()) {}

void Stream::onOpenOK() {
    std::lock_guard<std::mutex> lk(m_);
    opened_ = true;
    lastActivity_ = nowMs();
    cv_.notify_all();
}

bool Stream::openWait(const std::string&, uint16_t, int timeoutMs) {
    std::unique_lock<std::mutex> lk(m_);
    bool ok = cv_.wait_for(lk, std::chrono::milliseconds(timeoutMs), [&] { return opened_ || openFailed_; });
    return ok && opened_;
}

void Stream::sendAck() {
    std::vector<uint8_t> f;
    f.push_back(4); put32(f, id); put32(f, rcvNext_);
    uint16_t wnd = rbuf_.size() > 512 * 1024 ? 4 : 64;
    put16(f, wnd);
    send_(f);
}

void Stream::onData(uint32_t seq, const uint8_t* p, size_t n) {
    std::lock_guard<std::mutex> lk(m_);
    lastActivity_ = nowMs();
    if (seq == rcvNext_) {
        rbuf_.append((const char*)p, n);
        rcvNext_ += uint32_t(n);
        while (true) {
            auto it = ooo_.find(rcvNext_);
            if (it == ooo_.end()) break;
            rbuf_.append((const char*)it->second.data(), it->second.size());
            rcvNext_ += uint32_t(it->second.size());
            ooo_.erase(it);
        }
    } else if (int32_t(seq - rcvNext_) > 0 && ooo_.size() < 2048) {
        ooo_[seq].assign(p, p + n);
    }
    sendAck();
    cv_.notify_all();
}

void Stream::onAck(uint32_t ack, uint16_t wnd) {
    std::lock_guard<std::mutex> lk(m_);
    lastActivity_ = nowMs();
    auto it = std::remove_if(unacked_.begin(), unacked_.end(), [&](const Segment& s) {
        return uint32_t(s.seq + s.data.size()) <= ack;
    });
    unacked_.erase(it, unacked_.end());
    if (wnd > 0) peerWnd_ = std::min<uint16_t>(64, wnd);
    rto_ = 400;
    if (!unacked_.empty()) unacked_[0].sent = nowMs();
    cv_.notify_all();
}

void Stream::onFin() {
    std::lock_guard<std::mutex> lk(m_);
    fin_ = true;
    cv_.notify_all();
}

void Stream::onRst() {
    std::lock_guard<std::mutex> lk(m_);
    closed_ = true;
    cv_.notify_all();
}

void Stream::write(const uint8_t* p, size_t n) {
    std::unique_lock<std::mutex> lk(m_);
    if (closed_) return;
    size_t off = 0;
    while (off < n) {
        cv_.wait(lk, [&] { return unacked_.size() < peerWnd_ || closed_; });
        if (closed_) return;
        size_t chunk = std::min<size_t>(1000, n - off);
        Segment seg;
        seg.seq = nextSeq_;
        seg.data.assign(p + off, p + off + chunk);
        seg.sent = nowMs();
        nextSeq_ += uint32_t(chunk);
        unacked_.push_back(seg);
        std::vector<uint8_t> f;
        f.push_back(3); put32(f, id); put32(f, seg.seq); put16(f, uint16_t(chunk));
        f.insert(f.end(), seg.data.begin(), seg.data.end());
        send_(f);
        off += chunk;
    }
}

void Stream::closeWrite() {
    std::vector<uint8_t> f;
    f.push_back(5); put32(f, id);
    {
        std::lock_guard<std::mutex> lk(m_);
        send_(f);
    }
}

bool Stream::read(std::vector<uint8_t>& out) {
    std::unique_lock<std::mutex> lk(m_);
    while (rbuf_.empty() && !fin_ && !closed_) {
        cv_.wait(lk);
        if (!rbuf_.empty()) break;
        if (rbuf_.empty() && !fin_ && !closed_) continue;
        sendAck();
        return false;
    }
    if (rbuf_.empty()) { sendAck(); return false; }
    out.assign(rbuf_.begin(), rbuf_.end());
    rbuf_.clear();
    sendAck();
    return true;
}

void Stream::pump(SOCKET local) {
    auto self = shared_from_this();
    std::thread([self, local]() {
        char buf[16384];
        while (true) {
            int n = recv(local, buf, sizeof(buf), 0);
            if (n <= 0) break;
            self->write((uint8_t*)buf, n);
        }
        self->closeWrite();
    }).detach();
    std::vector<uint8_t> out;
    while (read(out)) {
        size_t off = 0;
        while (off < out.size()) {
            int n = send(local, (const char*)out.data() + off, int(out.size() - off), 0);
            if (n <= 0) break;
            off += n;
        }
        if (off < out.size()) break;
    }
    shutdown(local, SD_BOTH);
    closesocket(local);
}

void Stream::retransmit(uint64_t now) {
    std::lock_guard<std::mutex> lk(m_);
    if (unacked_.empty()) return;
    if (now - unacked_[0].sent < rto_) return;
    rto_ = std::min<uint64_t>(5000, rto_ * 2);
    std::vector<Segment> copy = unacked_;
    for (auto& seg : copy) {
        std::vector<uint8_t> f;
        f.push_back(3); put32(f, id); put32(f, seg.seq); put16(f, uint16_t(seg.data.size()));
        f.insert(f.end(), seg.data.begin(), seg.data.end());
        send_(f);
    }
    for (auto& seg : unacked_) seg.sent = now;
}

bool Stream::expired(uint64_t now) const {
    return now - lastActivity_ > 3600000;
}

Mux::Mux(SendFn send, DialFn dial) : send_(std::move(send)), dial_(std::move(dial)) {
    std::thread([this]() { background(); }).detach();
}
Mux::~Mux() { stop_.store(true); }
void Mux::remove(uint32_t id) {
    std::lock_guard<std::mutex> lk(m_);
    streams_.erase(id);
}

void Mux::sendFrame(uint8_t sub, uint32_t id, const uint8_t* payload, size_t n) {
    std::vector<uint8_t> f;
    f.push_back(sub); put32(f, id);
    if (n) f.insert(f.end(), payload, payload + n);
    send_(f);
}

std::shared_ptr<Stream> Mux::open(const std::string& ip, uint16_t port) {
    std::shared_ptr<Stream> s;
    {
        std::lock_guard<std::mutex> lk(m_);
        uint32_t id = nextId_++;
        s = std::make_shared<Stream>(send_, id);
        streams_[id] = s;
        uint32_t addr = inet_addr(ip.c_str());
        std::vector<uint8_t> payload;
        payload.push_back(uint8_t(addr)); payload.push_back(uint8_t(addr >> 8));
        payload.push_back(uint8_t(addr >> 16)); payload.push_back(uint8_t(addr >> 24));
        put16(payload, port);
        sendFrame(1, id, payload.data(), payload.size());
    }
    if (!s->openWait(ip, port, 10000)) {
        sendFrame(6, s->id, NULL, 0);
        std::lock_guard<std::mutex> lk(m_);
        streams_.erase(s->id);
        return nullptr;
    }
    return s;
}

void Mux::handle(const uint8_t* f, size_t n) {
    if (n < 5) return;
    uint8_t sub = f[0];
    uint32_t id = get32(f + 1);
    if (sub == 1) {
        if (n < 11) return;
        uint32_t addr; memcpy(&addr, f + 5, 4);
        uint16_t port = get16(f + 9);
        char ipbuf[32];
        snprintf(ipbuf, sizeof(ipbuf), "%u.%u.%u.%u", addr & 255, (addr >> 8) & 255, (addr >> 16) & 255, (addr >> 24) & 255);
        SOCKET local = dial_(ipbuf, port);
        if (local == INVALID_SOCKET) { sendFrame(6, id, NULL, 0); return; }
        auto s = std::make_shared<Stream>(send_, id);
        {
            std::lock_guard<std::mutex> lk(m_);
            streams_[id] = s;
        }
        s->onOpenOK();
        uint16_t zero = 0;
        sendFrame(2, id, (const uint8_t*)&zero, 2);
        std::thread([s, local, this, id]() {
            s->pump(local);
            shutdown(local, SD_BOTH);
            closesocket(local);
            remove(id);
        }).detach();
        return;
    }
    std::shared_ptr<Stream> s;
    {
        std::lock_guard<std::mutex> lk(m_);
        auto it = streams_.find(id);
        if (it != streams_.end()) s = it->second;
    }
    if (!s) {
        if (sub == 3) sendFrame(6, id, NULL, 0);
        return;
    }
    switch (sub) {
    case 2: if (n >= 7) s->onOpenOK(); break;
    case 3: if (n >= 11) s->onData(get32(f + 5), f + 11, n - 11); break;
    case 4: if (n >= 11) s->onAck(get32(f + 5), get16(f + 9)); break;
    case 5: s->onFin(); break;
    case 6: s->onRst(); break;
    }
}

void Mux::background() {
    while (!stop_.load()) {
        Sleep(100);
        if (stop_.load()) break;
        uint64_t now = nowMs();
        std::vector<std::shared_ptr<Stream>> all;
        {
            std::lock_guard<std::mutex> lk(m_);
            for (auto& kv : streams_) all.push_back(kv.second);
        }
        for (auto& s : all) {
            s->retransmit(now);
            if (s->expired(now)) {
                std::lock_guard<std::mutex> lk(m_);
                streams_.erase(s->id);
            }
        }
    }
}
