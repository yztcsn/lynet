#pragma once
#include <string>
#include <vector>
#include <cstdint>

std::string hexEncode(const uint8_t* data, size_t len);
bool hexDecode(const std::string& hex, uint8_t* out, size_t len);
std::string base64Encode(const uint8_t* data, size_t len);
bool base64Decode(const std::string& s, uint8_t* out, size_t len);

void x25519Generate(uint8_t priv[32], uint8_t pub[32]);
bool x25519PubFromPriv(const uint8_t priv[32], uint8_t pub[32]);
void x25519ScalarMult(uint8_t out[32], const uint8_t priv[32], const uint8_t pub[32]);

bool hkdfSha256(const uint8_t* secret, size_t secretLen,
                const uint8_t* salt, size_t saltLen,
                const std::string& info, uint8_t out[32]);

bool aesGcmEncrypt(const uint8_t key[32], const uint8_t nonce[12],
                   const uint8_t* plain, size_t plainLen,
                   const uint8_t* aad, size_t aadLen,
                   uint8_t* outCipher, uint8_t outTag[16]);

bool aesGcmDecrypt(const uint8_t key[32], const uint8_t nonce[12],
                   const uint8_t* cipher, size_t cipherLen,
                   const uint8_t tag[16],
                   const uint8_t* aad, size_t aadLen,
                   uint8_t* outPlain);
