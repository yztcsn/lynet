#pragma once
#include <winsock2.h>
#include <string>
#include <memory>
#include "stream.h"
#include <vector>

void startProxy();
std::shared_ptr<Mux> muxForIp(const std::string& ip);
SOCKET dialLocal(const std::string& ip, uint16_t port);
SOCKET dialTunnel(const std::string& ip, uint16_t port);
