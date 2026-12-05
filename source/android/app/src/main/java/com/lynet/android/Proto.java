package com.lynet.android;

import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * Wire format compatible with lynet/internal/proto (Go).
 *
 * Full packet:  magic(2) 'L''Y' | ver(1) | type(1) | sender(8) | receiver(8) | nonce(12)
 *               | AES-GCM(ciphertext+16 tag, AAD=header[0:20])
 * Fast packet:  same 32-byte outer header but type=3, header[0:20] XOR mask,
 *               nonce at [20:32], 16-byte tag at [32:48], plaintext payload after.
 * Raw packet:   magic/ver/type | sender(8) | receiver(8) | seq(4) = 24 bytes, then plaintext.
 */
final class Proto {
    static final byte MAGIC0 = 0x4c;
    static final byte MAGIC1 = 0x59;
    static final byte VERSION = 1;

    static final byte TYPE_PUNCH = 1;
    static final byte TYPE_DATA = 2;
    static final byte TYPE_FAST = 3;
    static final byte TYPE_RAW = 4;

    static final int HEADER_LEN = 32;
    static final int FAST_HEADER_LEN = 48;
    static final int RAW_HEADER_LEN = 24;

    static final byte INNER_IP = 1;
    static final byte INNER_PING = 2;
    static final byte INNER_PONG = 3;
    static final byte INNER_STREAM = 4;
    static final byte INNER_KEEP = 5;
    static final byte INNER_BYE = 6;
    static final byte INNER_RELAY = 7;
    static final byte RELAY_REQUEST = 1;
    static final byte RELAY_FORWARD = 2;
    // Server-relay envelopes. Pure forwarder: the server never decrypts.
    // Up  : 'L' 'Y' 'R' 1 | target(8) | origin(8) | toklen(1) | token(N) | LY frame
    // Down: 'L' 'Y' 'F' 1 | origin(8) | LY frame
    static final byte RELAY_UP0 = 0x4c, RELAY_UP1 = 0x59, RELAY_UP2 = 0x52;
    static final byte RELAY_DOWN0 = 0x4c, RELAY_DOWN1 = 0x59, RELAY_DOWN2 = 0x46;
    static final byte RELAY_ENV_VER = 1;
    static final int RELAY_UP_HEAD = 4 + 8 + 8 + 1, RELAY_DOWN_HEAD = 4 + 8;
    static final String SERVER_RELAY_ID = "ffffffffffffffff";

    static final String KEEP_FAST_TOKEN = "fast=1";
    static final String KEEP_RAW_TOKEN = "raw=1";

    private static final SecureRandom RNG = new SecureRandom();

    private Proto() {}

    /** Relay request: INNER_RELAY | mode | target(8) | origin(8) | inner. */
    static byte[] encodeRelayRequest(byte[] target, byte[] origin, byte[] inner) {
        byte[] out = new byte[18 + inner.length];
        out[0] = INNER_RELAY; out[1] = RELAY_REQUEST;
        System.arraycopy(target, 0, out, 2, 8);
        System.arraycopy(origin, 0, out, 10, 8);
        System.arraycopy(inner, 0, out, 18, inner.length);
        return out;
    }

    /** Relay forward: INNER_RELAY | mode | origin(8) | inner. */
    static byte[] encodeRelayForward(byte[] origin, byte[] inner) {
        byte[] out = new byte[10 + inner.length];
        out[0] = INNER_RELAY; out[1] = RELAY_FORWARD;
        System.arraycopy(origin, 0, out, 2, 8);
        System.arraycopy(inner, 0, out, 10, inner.length);
        return out;
    }

    static final class RelayEnvelope {
        byte mode;
        byte[] target;
        byte[] origin;
        byte[] payload;
    }

    static RelayEnvelope decodeRelay(byte[] inner) {
        if (inner.length < 10 || inner[0] != INNER_RELAY) return null;
        RelayEnvelope env = new RelayEnvelope();
        env.mode = inner[1];
        if (env.mode == RELAY_REQUEST) {
            if (inner.length < 18) return null;
            env.target = Arrays.copyOfRange(inner, 2, 10);
            env.origin = Arrays.copyOfRange(inner, 10, 18);
            env.payload = Arrays.copyOfRange(inner, 18, inner.length);
            return env;
        }
        if (env.mode == RELAY_FORWARD) {
            env.target = new byte[8];
            env.origin = Arrays.copyOfRange(inner, 2, 10);
            env.payload = Arrays.copyOfRange(inner, 10, inner.length);
            return env;
        }
        return null;
    }

    /** Per-peer session: derived keys plus the fast-header mask. */
    static final class Session {
        final byte[] aeadKey;
        final byte[] fastKey;
        final byte[] mask = new byte[20];
        // 同一 Session 会被 tun 线程与 punch 线程并发使用，序号必须原子递增。
        final AtomicInteger seq = new AtomicInteger();

        Session(byte[] priv, byte[] peerPub, byte[] self, byte[] peer) throws GeneralSecurityException {
            byte[] shared = X25519.x25519(priv, peerPub);
            // Deterministic sort of the two 8-byte IDs, identical to Go's sort.Slice.
            byte[] a = self, b = peer;
            if (compare8(a, b) > 0) {
                byte[] t = a; a = b; b = t;
            }
            byte[] salt = new byte[16];
            System.arraycopy(a, 0, salt, 0, 8);
            System.arraycopy(b, 0, salt, 8, 8);
            aeadKey = Crypto.hkdf(shared, salt, "lynet-session-v1", 32);
            fastKey = Crypto.hkdf(aeadKey, null, "lynet-fast-header-v1", 32);
            byte[] maskNonce = "lynet-header".getBytes(StandardCharsets.US_ASCII);
            byte[] sealed = Crypto.gcmSeal(fastKey, Arrays.copyOf(maskNonce, 12), new byte[20], null);
            System.arraycopy(sealed, 0, mask, 0, 20);
        }

        byte[] seal(byte type, byte[] sender, byte[] receiver, byte[] inner) throws GeneralSecurityException {
            byte[] pkt = new byte[HEADER_LEN + inner.length];
            pkt[0] = MAGIC0; pkt[1] = MAGIC1; pkt[2] = VERSION; pkt[3] = type;
            System.arraycopy(sender, 0, pkt, 4, 8);
            System.arraycopy(receiver, 0, pkt, 12, 8);
            byte[] nonce = new byte[12];
            RNG.nextBytes(nonce);
            System.arraycopy(nonce, 0, pkt, 20, 12);
            byte[] aad = Arrays.copyOf(pkt, 20);
            byte[] ct = Crypto.gcmSeal(aeadKey, nonce, inner, aad);
            byte[] out = Arrays.copyOf(pkt, HEADER_LEN + ct.length);
            System.arraycopy(ct, 0, out, HEADER_LEN, ct.length);
            return out;
        }

        byte[] sealFast(byte[] sender, byte[] receiver, byte[] inner) throws GeneralSecurityException {
            byte[] pkt = new byte[FAST_HEADER_LEN + inner.length];
            pkt[0] = MAGIC0; pkt[1] = MAGIC1; pkt[2] = VERSION; pkt[3] = TYPE_FAST;
            System.arraycopy(sender, 0, pkt, 4, 8);
            System.arraycopy(receiver, 0, pkt, 12, 8);
            byte[] nonce = new byte[12];
            RNG.nextBytes(nonce);
            byte[] header = Arrays.copyOf(pkt, 20);
            byte[] tag = Crypto.gcmSeal(fastKey, nonce, new byte[0], header); // AAD-only -> 16-byte tag
            for (int i = 0; i < 20; i++) {
                pkt[i] ^= mask[i];
            }
            System.arraycopy(nonce, 0, pkt, 20, 12);
            System.arraycopy(tag, 0, pkt, 32, 16);
            System.arraycopy(inner, 0, pkt, FAST_HEADER_LEN, inner.length);
            return pkt;
        }

        byte[] sealRaw(byte[] sender, byte[] receiver, byte[] inner) {
            byte[] pkt = new byte[RAW_HEADER_LEN + inner.length];
            pkt[0] = MAGIC0; pkt[1] = MAGIC1; pkt[2] = VERSION; pkt[3] = TYPE_RAW;
            System.arraycopy(sender, 0, pkt, 4, 8);
            System.arraycopy(receiver, 0, pkt, 12, 8);
            int s = seq.incrementAndGet();
            pkt[20] = (byte) (s >>> 24); pkt[21] = (byte) (s >>> 16);
            pkt[22] = (byte) (s >>> 8); pkt[23] = (byte) s;
            System.arraycopy(inner, 0, pkt, RAW_HEADER_LEN, inner.length);
            return pkt;
        }

        /** Decrypt a packet, returning the inner payload (first byte is inner type). */
        byte[] open(byte[] pkt) throws GeneralSecurityException {
            if (pkt.length < RAW_HEADER_LEN + 1) throw new GeneralSecurityException("short");
            if (pkt[0] == MAGIC0 && pkt[1] == MAGIC1 && pkt[2] == VERSION && pkt[3] == TYPE_RAW) {
                return Arrays.copyOfRange(pkt, RAW_HEADER_LEN, pkt.length);
            }
            if (pkt.length < HEADER_LEN + 16) throw new GeneralSecurityException("short");
            if (pkt[0] == MAGIC0 && pkt[1] == MAGIC1 && pkt[2] == VERSION) {
                byte[] nonce = Arrays.copyOfRange(pkt, 20, 32);
                byte[] aad = Arrays.copyOf(pkt, 20);
                byte[] ct = Arrays.copyOfRange(pkt, HEADER_LEN, pkt.length);
                return Crypto.gcmOpen(aeadKey, nonce, ct, aad);
            }
            // Fast: unmask header, verify the 16-byte AAD-only tag.
            if (pkt.length < FAST_HEADER_LEN + 1) throw new GeneralSecurityException("short");
            byte[] header = new byte[20];
            for (int i = 0; i < 20; i++) header[i] = (byte) (pkt[i] ^ mask[i]);
            if (header[0] != MAGIC0 || header[1] != MAGIC1 || header[2] != VERSION || header[3] != TYPE_FAST) {
                throw new GeneralSecurityException("bad header");
            }
            byte[] nonce = Arrays.copyOfRange(pkt, 20, 32);
            byte[] tag = Arrays.copyOfRange(pkt, 32, 48);
            Crypto.gcmOpen(fastKey, nonce, tag, header); // verifies tag
            return Arrays.copyOfRange(pkt, FAST_HEADER_LEN, pkt.length);
        }

        /** Unmask a fast header to recover the original routing header. */
        byte[] unmaskHeader(byte[] pkt) {
            byte[] header = new byte[20];
            for (int i = 0; i < 20 && i < pkt.length; i++) header[i] = (byte) (pkt[i] ^ mask[i]);
            return header;
        }
    }

    static byte[] senderId(byte[] pkt) {
        if (pkt.length < RAW_HEADER_LEN) return null;
        return Arrays.copyOfRange(pkt, 4, 12);
    }

    static byte[] receiverId(byte[] pkt) {
        if (pkt.length < RAW_HEADER_LEN) return null;
        return Arrays.copyOfRange(pkt, 12, 20);
    }

    static byte[] encodeKeep(List<String> endpoints) {
        byte[] buf = new byte[1];
        if (endpoints.size() > 255) {
            endpoints = endpoints.subList(0, 255);
        }
        buf[0] = (byte) endpoints.size();
        for (String e : endpoints) {
            byte[] b = e.getBytes(StandardCharsets.UTF_8);
            if (b.length > 255) continue;
            byte[] nb = new byte[1 + b.length];
            nb[0] = (byte) b.length;
            System.arraycopy(b, 0, nb, 1, b.length);
            buf = concat(buf, nb);
        }
        return buf;
    }

    static List<String> decodeKeep(byte[] b) {
        List<String> out = new ArrayList<>();
        if (b.length < 1) return out;
        int n = b[0] & 0xff;
        int p = 1;
        for (int i = 0; i < n && p < b.length; i++) {
            int len = b[p++] & 0xff;
            if (p + len > b.length) break;
            out.add(new String(b, p, len, StandardCharsets.UTF_8));
            p += len;
        }
        return out;
    }

    static byte[] putU64(long v) {
        byte[] b = new byte[8];
        for (int i = 7; i >= 0; i--) {
            b[i] = (byte) v;
            v >>>= 8;
        }
        return b;
    }

    static long getU64(byte[] b, int off) {
        long v = 0;
        for (int i = 0; i < 8; i++) {
            v = (v << 8) | (b[off + i] & 0xffL);
        }
        return v;
    }

    static int compare8(byte[] a, byte[] b) {
        for (int i = 0; i < 8; i++) {
            int d = (a[i] & 0xff) - (b[i] & 0xff);
            if (d != 0) return d;
        }
        return 0;
    }

    static byte[] concat(byte[] a, byte[] b) {
        byte[] r = Arrays.copyOf(a, a.length + b.length);
        System.arraycopy(b, 0, r, a.length, b.length);
        return r;
    }

    static String hex(byte[] b) {
        StringBuilder sb = new StringBuilder();
        for (byte x : b) sb.append(String.format("%02x", x & 0xff));
        return sb.toString();
    }

    static byte[] unhex(String s) {
        byte[] out = new byte[s.length() / 2];
        for (int i = 0; i < out.length; i++) {
            out[i] = (byte) Integer.parseInt(s.substring(i * 2, i * 2 + 2), 16);
        }
        return out;
    }
}
