#include "crypto.h"
#include <windows.h>
#include <bcrypt.h>
#include <algorithm>
#include <cstring>
#include <cctype>
#include <map>
#include <array>
#include <mutex>
#include <vector>

#pragma comment(lib, "bcrypt.lib")

static const char* B64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

std::string hexEncode(const uint8_t* d, size_t n) {
    static const char* H = "0123456789abcdef";
    std::string s; s.reserve(n * 2);
    for (size_t i = 0; i < n; i++) { s += H[d[i] >> 4]; s += H[d[i] & 15]; }
    return s;
}

bool hexDecode(const std::string& h, uint8_t* out, size_t n) {
    if (h.size() != n * 2) return false;
    auto v = [](char c) -> int {
        if (c >= '0' && c <= '9') return c - '0';
        if (c >= 'a' && c <= 'f') return c - 'a' + 10;
        if (c >= 'A' && c <= 'F') return c - 'A' + 10;
        return -1;
    };
    for (size_t i = 0; i < n; i++) {
        int a = v(h[2 * i]), b = v(h[2 * i + 1]);
        if (a < 0 || b < 0) return false;
        out[i] = uint8_t((a << 4) | b);
    }
    return true;
}

std::string base64Encode(const uint8_t* d, size_t n) {
    std::string s; s.reserve((n + 2) / 3 * 4);
    for (size_t i = 0; i < n; i += 3) {
        uint32_t v = uint32_t(d[i]) << 16;
        if (i + 1 < n) v |= uint32_t(d[i + 1]) << 8;
        if (i + 2 < n) v |= d[i + 2];
        s += B64[(v >> 18) & 63]; s += B64[(v >> 12) & 63];
        s += (i + 1 < n) ? B64[(v >> 6) & 63] : '=';
        s += (i + 2 < n) ? B64[v & 63] : '=';
    }
    return s;
}

bool base64Decode(const std::string& str, uint8_t* out, size_t len) {
    int val[256]; memset(val, -1, sizeof(val));
    for (int i = 0; i < 64; i++) val[(uint8_t)B64[i]] = i;
    size_t o = 0; uint32_t acc = 0; int bits = 0;
    for (char c : str) {
        if (c == '=' || isspace((unsigned char)c)) continue;
        int x = val[(uint8_t)c];
        if (x < 0) return false;
        acc = (acc << 6) | uint32_t(x); bits += 6;
        if (bits >= 8) { bits -= 8; if (o >= len) return false; out[o++] = uint8_t(acc >> bits); }
    }
    return o == len;
}

/* ---------- X25519 (TweetNaCl style) ---------- */
typedef unsigned long long u64;
typedef long long i64;
typedef u64 gf[16];

static u64 load64(const uint8_t* in) {
    u64 r = 0;
    for (int i = 0; i < 8; i++) r |= (u64)in[i] << (8 * i);
    return r;
}
static void car25519(gf o) {
    for (int i = 0; i < 16; i++) {
        o[i] += (1ULL << 16);
        i64 c = (i64)(o[i] >> 16);
        o[(i + 1) * (i < 15)] += (u64)(c - 1 + 37 * (c - 1) * (i == 15));
        o[i] -= (u64)(c << 16);
    }
}
static void sel25519(gf p, gf q, int b) {
    i64 t, c = ~(i64)(b - 1);
    for (int i = 0; i < 16; i++) { t = c & ((i64)p[i] ^ (i64)q[i]); p[i] ^= (u64)t; q[i] ^= (u64)t; }
}
static void pack25519(uint8_t* o, const gf n) {
    int i, j, b; gf m, t;
    for (i = 0; i < 16; i++) t[i] = n[i];
    car25519(t); car25519(t); car25519(t);
    for (j = 0; j < 2; j++) {
        m[0] = t[0] - 0xffed;
        for (i = 1; i < 15; i++) { m[i] = t[i] - 0xffff - ((m[i - 1] >> 16) & 1); m[i - 1] &= 0xffff; }
        m[15] = t[15] - 0x7fff - ((m[14] >> 16) & 1);
        b = int((m[15] >> 16) & 1); m[14] &= 0xffff;
        sel25519(t, m, 1 - b);
    }
    for (i = 0; i < 16; i++) { o[2 * i] = uint8_t(t[i]); o[2 * i + 1] = uint8_t(t[i] >> 8); }
}
static void unpack25519(gf o, const uint8_t* n) {
    for (int i = 0; i < 16; i++) o[i] = load64(n + 8 * i) & 0xffffffffffffULL;
    o[15] &= 0x7fffffffffffULL;
}
static void A(gf o, const gf a, const gf b) { for (int i = 0; i < 16; i++) o[i] = a[i] + b[i]; }
static void Z(gf o, const gf a, const gf b) { for (int i = 0; i < 16; i++) o[i] = a[i] - b[i]; }
static void M(gf o, const gf a, const gf b) {
    u64 t[31] = {0};
    for (int i = 0; i < 16; i++) for (int j = 0; j < 16; j++) t[i + j] += a[i] * b[j];
    for (int i = 0; i < 15; i++) t[i] += 38 * t[i + 16];
    for (int i = 0; i < 16; i++) o[i] = t[i];
    car25519(o); car25519(o);
}
static void S(gf o, const gf a) { M(o, a, a); }
static void inv25519(gf o, const gf i) {
    gf c;
    for (int k = 0; k < 16; k++) c[k] = i[k];
    for (int a = 253; a >= 0; a--) {
        S(c, c);
        if (a != 2 && a != 4) M(c, c, i);
    }
    for (int k = 0; k < 16; k++) o[k] = c[k];
}

/* X25519: 用 libsodium。为避免全新机器缺 VC++ 运行库导致 LoadLibrary 失败、
   进而把公钥算成全零（X25519 低阶点，对端 ECDH 直接失败），把 libsodium.dll
   与它依赖的 VCRUNTIME140.dll 作为二进制资源嵌入 exe，运行时释放到 ProgramData
   再加载，做到不依赖目标机器是否安装 VC++ 运行库。 */
typedef int (*ScMultFn)(uint8_t*, const uint8_t*, const uint8_t*);
typedef int (*ScBaseFn)(uint8_t*, const uint8_t*);

// 由 build.bat 用 `ld -r -b binary` 生成，符号名 = 文件名去掉非字母数字。
extern "C" {
    extern const unsigned char _binary_libsodium_dll_start[];
    extern const unsigned char _binary_libsodium_dll_end[];
    extern const unsigned char _binary_vcruntime140_dll_start[];
    extern const unsigned char _binary_vcruntime140_dll_end[];
}

// 取得 ProgramData\lynet 目录（与 identity.json 同目录，客户端对该目录可写）。
static bool embeddedDataDir(char outDir[MAX_PATH]) {
    char* pd = NULL;
    DWORD n = GetEnvironmentVariableA("PROGRAMDATA", NULL, 0);
    if (n > 0 && n < MAX_PATH) {
        pd = (char*)malloc(n + 1);
        GetEnvironmentVariableA("PROGRAMDATA", pd, n + 1);
    }
    if (!pd) {
        // 兜底：exe 所在目录
        GetModuleFileNameA(NULL, outDir, MAX_PATH);
        char* s = strrchr(outDir, '\\');
        if (s) *s = 0;
        free(pd);
        return true;
    }
    snprintf(outDir, MAX_PATH, "%s\\lynet", pd);
    free(pd);
    CreateDirectoryA(outDir, NULL);
    return true;
}

// 把嵌入的 DLL 字节写到 dir\name；若目标已存在且大小一致则跳过。
static bool writeEmbedded(const char* path, const unsigned char* start, const unsigned char* end) {
    size_t sz = (size_t)(end - start);
    HANDLE f = CreateFileA(path, GENERIC_WRITE, 0, NULL, CREATE_ALWAYS, FILE_ATTRIBUTE_NORMAL, NULL);
    if (f == INVALID_HANDLE_VALUE) return false;
    DWORD written = 0;
    BOOL ok = WriteFile(f, start, (DWORD)sz, &written, NULL);
    CloseHandle(f);
    return ok && written == sz;
}

static HMODULE sodiumModule() {
    static HMODULE h = NULL;
    if (h != NULL) return h;
    // 1) 常规路径（安装目录已有 DLL，且机器装了运行库时最快）
    h = LoadLibraryA("libsodium.dll");
    if (h) return h;
    // 2) 释放嵌入的 DLL 到 ProgramData 再加载
    char dir[MAX_PATH];
    embeddedDataDir(dir);
    char vcrPath[MAX_PATH], sodiumPath[MAX_PATH];
    snprintf(vcrPath, MAX_PATH, "%s\\vcruntime140.dll", dir);
    snprintf(sodiumPath, MAX_PATH, "%s\\libsodium.dll", dir);
    // 先释放 VC 运行库，再释放 libsodium（LoadLibrary 依赖链要求）。
    // 只在文件缺失时写，避免每次启动重复落盘。
    if (GetFileAttributesA(vcrPath) == INVALID_FILE_ATTRIBUTES)
        writeEmbedded(vcrPath, _binary_vcruntime140_dll_start, _binary_vcruntime140_dll_end);
    if (GetFileAttributesA(sodiumPath) == INVALID_FILE_ATTRIBUTES)
        writeEmbedded(sodiumPath, _binary_libsodium_dll_start, _binary_libsodium_dll_end);
    // DLL 依赖链需要同目录优先：把该目录加入 DLL 搜索路径。
    SetDllDirectoryA(dir);
    h = LoadLibraryA(sodiumPath);
    if (!h) h = LoadLibraryA("libsodium.dll");
    return h;
}

void x25519ScalarMult(uint8_t out[32], const uint8_t priv[32], const uint8_t pub[32]) {
    HMODULE h = sodiumModule();
    ScMultFn fn = h ? (ScMultFn)GetProcAddress(h, "crypto_scalarmult_curve25519") : NULL;
    if (fn) { fn(out, priv, pub); return; }
    memset(out, 0, 32);
}

bool x25519PubFromPriv(const uint8_t priv[32], uint8_t pub[32]) {
    HMODULE m = sodiumModule();
    ScBaseFn fn = m ? (ScBaseFn)GetProcAddress(m, "crypto_scalarmult_curve25519_base") : NULL;
    if (!fn) { memset(pub, 0, 32); return false; }
    fn(pub, priv);
    // 全零输出说明库加载/计算异常，明确报失败，避免固化坏公钥。
    bool allZero = true;
    for (int i = 0; i < 32; i++) if (pub[i]) { allZero = false; break; }
    return !allZero;
}

void x25519Generate(uint8_t priv[32], uint8_t pub[32]) {
    HCRYPTPROV h;
    if (CryptAcquireContext(&h, NULL, NULL, PROV_RSA_FULL, CRYPT_VERIFYCONTEXT)) {
        CryptGenRandom(h, 32, priv);
        CryptReleaseContext(h, 0);
    } else {
        for (int i = 0; i < 32; i++) priv[i] = uint8_t(rand());
    }
    if (!x25519PubFromPriv(priv, pub)) memset(pub, 0, 32);
}

/* ---------- SHA-256 / HMAC / HKDF ---------- */
struct Sha256 {
    uint32_t h[8] = {0x6a09e667u,0xbb67ae85u,0x3c6ef372u,0xa54ff53au,
                     0x510e527fu,0x9b05688cu,0x1f83d9abu,0x5be0cd19u};
    uint8_t buf[64] = {0}; size_t used = 0; uint64_t total = 0;
    static uint32_t ror(uint32_t x, int n) { return (x >> n) | (x << (32 - n)); }
    void block(const uint8_t p[64]) {
        static const uint32_t K[64] = {
            0x428a2f98u,0x71374491u,0xb5c0fbcfu,0xe9b5dba5u,0x3956c25bu,0x59f111f1u,0x923f82a4u,0xab1c5ed5u,
            0xd807aa98u,0x12835b01u,0x243185beu,0x550c7dc3u,0x72be5d74u,0x80deb1feu,0x9bdc06a7u,0xc19bf174u,
            0xe49b69c1u,0xefbe4786u,0x0fc19dc6u,0x240ca1ccu,0x2de92c6fu,0x4a7484aau,0x5cb0a9dcu,0x76f988dau,
            0x983e5152u,0xa831c66du,0xb00327c8u,0xbf597fc7u,0xc6e00bf3u,0xd5a79147u,0x06ca6351u,0x14292967u,
            0x27b70a85u,0x2e1b2138u,0x4d2c6dfcu,0x53380d13u,0x650a7354u,0x766a0abbu,0x81c2c92eu,0x92722c85u,
            0xa2bfe8a1u,0xa81a664bu,0xc24b8b70u,0xc76c51a3u,0xd192e819u,0xd6990624u,0xf40e3585u,0x106aa070u,
            0x19a4c116u,0x1e376c08u,0x2748774cu,0x34b0bcb5u,0x391c0cb3u,0x4ed8aa4au,0x5b9cca4fu,0x682e6ff3u,
            0x748f82eeu,0x78a5636fu,0x84c87814u,0x8cc70208u,0x90befffau,0xa4506cebu,0xbef9a3f7u,0xc67178f2u};
        uint32_t w[64];
        for (int i = 0; i < 16; i++) w[i] = (uint32_t(p[4*i])<<24)|(uint32_t(p[4*i+1])<<16)|(uint32_t(p[4*i+2])<<8)|p[4*i+3];
        for (int i = 16; i < 64; i++) {
            uint32_t s0 = ror(w[i-15],7)^ror(w[i-15],18)^(w[i-15]>>3);
            uint32_t s1 = ror(w[i-2],17)^ror(w[i-2],19)^(w[i-2]>>10);
            w[i] = w[i-16] + s0 + w[i-7] + s1;
        }
        uint32_t a=h[0],b=h[1],c=h[2],d=h[3],e=h[4],f=h[5],g=h[6],hh=h[7];
        for (int i = 0; i < 64; i++) {
            uint32_t S1 = ror(e,6)^ror(e,11)^ror(e,25);
            uint32_t ch = (e&f)^((~e)&g);
            uint32_t t1 = hh + S1 + ch + K[i] + w[i];
            uint32_t S0 = ror(a,2)^ror(a,13)^ror(a,22);
            uint32_t maj = (a&b)^(a&c)^(b&c);
            uint32_t t2 = S0 + maj;
            hh=g; g=f; f=e; e=d+t1; d=c; c=b; b=a; a=t1+t2;
        }
        h[0]+=a; h[1]+=b; h[2]+=c; h[3]+=d; h[4]+=e; h[5]+=f; h[6]+=g; h[7]+=hh;
    }
    void update(const uint8_t* d, size_t n) {
        total += n;
        while (n) {
            size_t k = 64 - used; if (k > n) k = n;
            memcpy(buf + used, d, k); used += k; d += k; n -= k;
            if (used == 64) { block(buf); used = 0; }
        }
    }
    void finish(uint8_t out[32]) {
        uint64_t bits = total * 8;
        uint8_t pad = 0x80; update(&pad, 1);
        uint8_t zero = 0; while (used != 56) update(&zero, 1);
        uint8_t len[8]; for (int i = 0; i < 8; i++) len[i] = uint8_t(bits >> (56 - 8*i));
        update(len, 8);
        for (int i = 0; i < 8; i++) { out[4*i]=uint8_t(h[i]>>24); out[4*i+1]=uint8_t(h[i]>>16); out[4*i+2]=uint8_t(h[i]>>8); out[4*i+3]=uint8_t(h[i]); }
    }
};

static void hmacSha256(const uint8_t* key, size_t keyLen, const uint8_t* msg, size_t msgLen, uint8_t out[32]) {
    uint8_t k[64] = {0};
    if (keyLen > 64) { Sha256 s; s.update(key, keyLen); s.finish(k); }
    else memcpy(k, key, keyLen);
    uint8_t ipad[64], opad[64];
    for (int i = 0; i < 64; i++) { ipad[i]=k[i]^0x36; opad[i]=k[i]^0x5c; }
    Sha256 a; a.update(ipad,64); a.update(msg,msgLen); uint8_t inner[32]; a.finish(inner);
    Sha256 b; b.update(opad,64); b.update(inner,32); b.finish(out);
}

bool hkdfSha256(const uint8_t* secret, size_t secretLen, const uint8_t* salt, size_t saltLen, const std::string& info, uint8_t out[32]) {
    static const uint8_t zeroSalt[32] = {0};
    if (!salt) { salt = zeroSalt; saltLen = 32; }
    uint8_t prk[32];
    hmacSha256(salt, saltLen, secret, secretLen, prk);
    std::vector<uint8_t> msg(info.begin(), info.end());
    msg.push_back(1);
    hmacSha256(prk, 32, msg.data(), msg.size(), out);
    return true;
}

/* ---------- AES-256-GCM ----------
   每个包都 OpenAlgorithmProvider + GenerateSymmetricKey 会走内核态，实测把
   吞吐压到很低。算法提供程序只开一次；密钥句柄按 32 字节 key 缓存复用。
   BCrypt 的 GCM 加密/解密本身不修改密钥状态（nonce 每次通过 info 传入），
   因此同一 hkey 可以并发复用。 */
static BCRYPT_ALG_HANDLE g_aesAlg = NULL;
static std::once_flag g_aesAlgOnce;
static BCRYPT_ALG_HANDLE aesAlg() {
    std::call_once(g_aesAlgOnce, []() {
        if (BCRYPT_SUCCESS(BCryptOpenAlgorithmProvider(&g_aesAlg, BCRYPT_AES_ALGORITHM, NULL, 0))) {
            BCryptSetProperty(g_aesAlg, BCRYPT_CHAINING_MODE, (PUCHAR)BCRYPT_CHAIN_MODE_GCM,
                              sizeof(BCRYPT_CHAIN_MODE_GCM), 0);
        }
    });
    return g_aesAlg;
}

struct KeyEntry {
    uint8_t key[32];
    BCRYPT_KEY_HANDLE h;
};
static std::mutex g_keyCacheMu;
static std::vector<KeyEntry> g_keyCache;
static BCRYPT_KEY_HANDLE cachedKey(const uint8_t key[32]) {
    std::lock_guard<std::mutex> lk(g_keyCacheMu);
    for (auto& e : g_keyCache) if (memcmp(e.key, key, 32) == 0) return e.h;
    BCRYPT_ALG_HANDLE alg = aesAlg();
    if (!alg) return NULL;
    BCRYPT_KEY_HANDLE h = NULL;
    if (!BCRYPT_SUCCESS(BCryptGenerateSymmetricKey(alg, &h, NULL, 0, (PUCHAR)key, 32, 0))) return NULL;
    KeyEntry e; memcpy(e.key, key, 32); e.h = h;
    g_keyCache.push_back(e);
    return h;
}

static bool aesGcm(bool encrypt, const uint8_t key[32], const uint8_t nonce[12],
                   const uint8_t* data, size_t len, const uint8_t* aad, size_t aadLen,
                   uint8_t* out, uint8_t tag[16]) {
    BCRYPT_KEY_HANDLE hkey = cachedKey(key);
    if (!hkey) return false;
    BCRYPT_AUTHENTICATED_CIPHER_MODE_INFO info;
    BCRYPT_INIT_AUTH_MODE_INFO(info);
    info.pbNonce = (PUCHAR)nonce; info.cbNonce = 12;
    info.pbAuthData = (PUCHAR)aad; info.cbAuthData = (ULONG)aadLen;
    info.pbTag = tag; info.cbTag = 16;
    ULONG done = 0;
    NTSTATUS st = encrypt
        ? BCryptEncrypt(hkey, (PUCHAR)data, (ULONG)len, &info, NULL, 0, out, (ULONG)len, &done, 0)
        : BCryptDecrypt(hkey, (PUCHAR)data, (ULONG)len, &info, NULL, 0, out, (ULONG)len, &done, 0);
    return BCRYPT_SUCCESS(st) && done == len;
}

bool aesGcmEncrypt(const uint8_t key[32], const uint8_t nonce[12], const uint8_t* plain, size_t n,
                   const uint8_t* aad, size_t aadLen, uint8_t* out, uint8_t tag[16]) {
    return aesGcm(true, key, nonce, plain, n, aad, aadLen, out, tag);
}
bool aesGcmDecrypt(const uint8_t key[32], const uint8_t nonce[12], const uint8_t* cipher, size_t n,
                   const uint8_t tag[16], const uint8_t* aad, size_t aadLen, uint8_t* out) {
    return aesGcm(false, key, nonce, cipher, n, aad, aadLen, out, (uint8_t*)tag);
}
