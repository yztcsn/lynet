package com.lynet.android;

import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.util.Arrays;
import javax.crypto.Cipher;
import javax.crypto.Mac;
import javax.crypto.spec.GCMParameterSpec;
import javax.crypto.spec.SecretKeySpec;

/**
 * Cryptographic helpers compatible with lynet's Go proto package:
 * HKDF-SHA256, AES-256-GCM full payload, and the "fast" header-only mode.
 */
final class Crypto {
    private Crypto() {}

    /** HMAC key blanking: JCE rejects an empty key, but HMAC pads keys to the
     *  block size, so an empty key is equivalent to 64 zero bytes (SHA-256 block). */
    private static byte[] hmacKey(byte[] k) {
        if (k != null && k.length > 0) return k;
        return new byte[64];
    }

    static byte[] hkdf(byte[] secret, byte[] salt, String info, int n) throws GeneralSecurityException {
        Mac ex = Mac.getInstance("HmacSHA256");
        ex.init(new SecretKeySpec(hmacKey(salt), "HmacSHA256"));
        byte[] prk = ex.doFinal(secret);
        byte[] out = new byte[0];
        byte[] t = new byte[0];
        byte[] infoBytes = info.getBytes(StandardCharsets.UTF_8);
        for (byte i = 1; out.length < n; i++) {
            Mac m = Mac.getInstance("HmacSHA256");
            m.init(new SecretKeySpec(prk, "HmacSHA256"));
            m.update(t);
            m.update(infoBytes);
            m.update(new byte[]{i});
            t = m.doFinal();
            out = Arrays.copyOf(out, out.length + t.length);
            System.arraycopy(t, 0, out, out.length - t.length, t.length);
        }
        return Arrays.copyOf(out, n);
    }

    /** AES-256-GCM seal; returns ciphertext with 16-byte tag appended. */
    static byte[] gcmSeal(byte[] key, byte[] nonce, byte[] plaintext, byte[] aad) throws GeneralSecurityException {
        Cipher c = Cipher.getInstance("AES/GCM/NoPadding");
        c.init(Cipher.ENCRYPT_MODE, new SecretKeySpec(key, "AES"), new GCMParameterSpec(128, nonce));
        if (aad != null) {
            c.updateAAD(aad);
        }
        return c.doFinal(plaintext);
    }

    /** AES-256-GCM open. */
    static byte[] gcmOpen(byte[] key, byte[] nonce, byte[] ciphertextWithTag, byte[] aad) throws GeneralSecurityException {
        Cipher c = Cipher.getInstance("AES/GCM/NoPadding");
        c.init(Cipher.DECRYPT_MODE, new SecretKeySpec(key, "AES"), new GCMParameterSpec(128, nonce));
        if (aad != null) {
            c.updateAAD(aad);
        }
        return c.doFinal(ciphertextWithTag);
    }
}
