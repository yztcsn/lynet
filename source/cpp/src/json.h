#pragma once
#include <string>
#include <vector>
#include <map>
#include <cctype>

struct Json {
    enum Type { Null, Bool, Num, Str, Arr, Obj } type = Null;
    bool b = false;
    double num = 0;
    std::string s;
    std::vector<Json> arr;
    std::map<std::string, Json> obj;

    bool has(const std::string& k) const { return type == Obj && obj.find(k) != obj.end(); }
    const Json& get(const std::string& k) const {
        static const Json null;
        auto it = obj.find(k);
        return it == obj.end() ? null : it->second;
    }
    std::string str(const std::string& k, const std::string& def = "") const {
        const Json& v = get(k);
        return v.type == Str ? v.s : def;
    }
    int integer(const std::string& k, int def = 0) const {
        const Json& v = get(k);
        return v.type == Num ? int(v.num) : def;
    }
    bool boolean(const std::string& k, bool def = false) const {
        const Json& v = get(k);
        return v.type == Bool ? v.b : def;
    }
};

class JsonParser {
    const char* p;
    const char* end;
    int depth = 0;
    void ws() { while (p < end && isspace((unsigned char)*p)) p++; }
    std::string parseString() {
        std::string out;
        if (p >= end || *p != '"') return out;
        p++;
        while (p < end && *p != '"') {
            if (*p == '\\') {
                p++;
                if (p >= end) { out.clear(); return out; }
                switch (*p) {
                    case 'n': out += '\n'; break;
                    case 'r': out += '\r'; break;
                    case 't': out += '\t'; break;
                    case 'b': out += '\b'; break;
                    case 'f': out += '\f'; break;
                    case 'u': {
                        unsigned cp = 0;
                        for (int i = 0; i < 4 && p[1]; i++) {
                            char c = *++p;
                            cp = cp * 16 + (isdigit(c) ? c - '0' : (c | 32) - 'a' + 10);
                        }
                        if (cp < 0x80) out += char(cp);
                        else if (cp < 0x800) { out += char(0xc0 | (cp >> 6)); out += char(0x80 | (cp & 63)); }
                        else { out += char(0xe0 | (cp >> 12)); out += char(0x80 | ((cp >> 6) & 63)); out += char(0x80 | (cp & 63)); }
                        break;
                    }
                    default: out += *p;
                }
                p++;
            } else { out += *p; p++; }
        }
        if (p < end && *p == '"') p++;
        return out;
    }
public:
    explicit JsonParser(const std::string& s) : p(s.c_str()), end(s.c_str() + s.size()) {}
    Json parse() { ws(); return value(); }
    bool done() { ws(); return p >= end; }
private:
    Json value() {
        if (++depth > 64) { --depth; return Json(); }
        Json v = valueInner();
        --depth;
        return v;
    }
    Json valueInner() {
        ws();
        Json v;
        if (*p == '"') { v.type = Json::Str; v.s = parseString(); return v; }
        if (*p == '{') {
            v.type = Json::Obj; p++;
            ws();
            if (*p == '}') { p++; return v; }
            while (*p) {
                ws();
                std::string k = parseString();
                ws();
                if (*p == ':') p++;
                v.obj[k] = value();
                ws();
                if (*p == ',') { p++; continue; }
                if (*p == '}') { p++; break; }
                break;
            }
            return v;
        }
        if (*p == '[') {
            v.type = Json::Arr; p++;
            ws();
            if (*p == ']') { p++; return v; }
            while (*p) {
                v.arr.push_back(value());
                ws();
                if (*p == ',') { p++; continue; }
                if (*p == ']') { p++; break; }
                break;
            }
            return v;
        }
        if (!strncmp(p, "true", 4)) { v.type = Json::Bool; v.b = true; p += 4; return v; }
        if (!strncmp(p, "false", 5)) { v.type = Json::Bool; v.b = false; p += 5; return v; }
        if (!strncmp(p, "null", 4)) { p += 4; return v; }
        const char* start = p;
        if (*p == '-' || isdigit((unsigned char)*p)) {
            if (*p == '-') p++;
            while (isdigit((unsigned char)*p)) p++;
            if (*p == '.') { p++; while (isdigit((unsigned char)*p)) p++; }
            v.type = Json::Num;
            v.num = atof(std::string(start, p - start).c_str());
        }
        return v;
    }
};
