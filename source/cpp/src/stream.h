#pragma once
#include <cstdint>
#include <functional>
#include <map>
#include <memory>
#include <mutex>
#include <condition_variable>
#include <atomic>
#include <string>
#include <vector>
#include <winsock2.h>

struct Segment {
    uint32_t seq = 0;
    std::vector<uint8_t> data;
    uint64_t sent = 0;
};

class Stream : public std::enable_shared_from_this<Stream> {
public:
    uint32_t id = 0;
    Stream(std::function<void(const std::vector<uint8_t>&)> sendFrame, uint32_t streamId);
    bool openWait(const std::string& ip, uint16_t port, int timeoutMs);
    void onOpenOK();
    void onData(uint32_t seq, const uint8_t* p, size_t n);
    void onAck(uint32_t ack, uint16_t wnd);
    void onFin();
    void onRst();
    void write(const uint8_t* p, size_t n);
    void closeWrite();
    bool read(std::vector<uint8_t>& out);
    void pump(SOCKET local);
    void retransmit(uint64_t now);
    bool expired(uint64_t now) const;
private:
    std::function<void(const std::vector<uint8_t>&)> send_;
    std::mutex m_;
    std::condition_variable cv_;
    uint32_t nextSeq_ = 1, rcvNext_ = 1, peerWnd_ = 64;
    uint64_t rto_ = 400, lastActivity_ = 0;
    std::vector<Segment> unacked_;
    std::map<uint32_t, std::vector<uint8_t>> ooo_;
    std::string rbuf_;
    bool opened_ = false, openFailed_ = false, fin_ = false, closed_ = false;
    void sendAck();
};

class Mux {
public:
    using SendFn = std::function<void(const std::vector<uint8_t>&)>;
    using DialFn = std::function<SOCKET(const std::string&, uint16_t)>;
    Mux(SendFn send, DialFn dial);
    std::shared_ptr<Stream> open(const std::string& ip, uint16_t port);
    void handle(const uint8_t* f, size_t n);
    void background();
    void remove(uint32_t id);
    ~Mux();
private:
    SendFn send_;
    DialFn dial_;
    std::mutex m_;
    std::map<uint32_t, std::shared_ptr<Stream>> streams_;
    uint32_t nextId_ = 1;
    std::atomic<bool> stop_{false};
    void sendFrame(uint8_t sub, uint32_t id, const uint8_t* payload, size_t n);
};
