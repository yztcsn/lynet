#pragma once
#include <string>

void startCtl();
void writeStatus();
std::string statusJson();
std::string httpGetCtl(const std::string& path);
bool httpPostCtl(const std::string& path);
