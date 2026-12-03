package com.lynet.android;

import java.math.BigInteger;
import java.security.SecureRandom;

/**
 * Minimal RFC 7748 X25519 implementation using BigInteger.
 * Needed because Android's JCE XDH key agreement is only available on API 31+.
 * Called only when establishing a session, so performance is not critical.
 */
final class X25519 {
    private static final BigInteger P = BigInteger.ONE.shiftLeft(255).subtract(BigInteger.valueOf(19));
    private static final BigInteger A24 = BigInteger.valueOf(121665);
    private static final byte[] BASE = new byte[32];

    static {
        BASE[0] = 9; // X25519 base point u-coordinate
    }

    private X25519() {}

    /** Generate a 32-byte private key. */
    static byte[] generatePrivateKey() {
        byte[] k = new byte[32];
        new SecureRandom().nextBytes(k);
        return k;
    }

    /** Derive the 32-byte public key from a private key. */
    static byte[] publicKey(byte[] privateKey) {
        return x25519(privateKey, BASE);
    }

    /** RFC 7748 X25519 scalar multiplication. */
    static byte[] x25519(byte[] scalar, byte[] point) {
        byte[] k = scalar.clone();
        k[0] &= 248;
        k[31] &= 127;
        k[31] |= 64;

        BigInteger kInt = leToBig(k);
        // RFC 7748: the u-coordinate input must be reduced mod 2^255 (mask the top bit).
        byte[] u = point.clone();
        u[31] &= 127;
        BigInteger x1 = leToBig(u).mod(P);
        BigInteger x2 = BigInteger.ONE;
        BigInteger z2 = BigInteger.ZERO;
        BigInteger x3 = x1;
        BigInteger z3 = BigInteger.ONE;
        int swap = 0;

        for (int t = 254; t >= 0; t--) {
            int kt = kInt.testBit(t) ? 1 : 0;
            swap ^= kt;
            if (swap != 0) {
                BigInteger tmp = x2; x2 = x3; x3 = tmp;
                tmp = z2; z2 = z3; z3 = tmp;
            }
            swap = kt;

            BigInteger a = x2.add(z2).mod(P);
            BigInteger aa = a.multiply(a).mod(P);
            BigInteger b = x2.subtract(z2).mod(P);
            BigInteger bb = b.multiply(b).mod(P);
            BigInteger e = aa.subtract(bb).mod(P);
            BigInteger c = x3.add(z3).mod(P);
            BigInteger d = x3.subtract(z3).mod(P);
            BigInteger da = d.multiply(a).mod(P);
            BigInteger cb = c.multiply(b).mod(P);
            x3 = da.add(cb).mod(P);
            x3 = x3.multiply(x3).mod(P);
            z3 = da.subtract(cb).mod(P);
            z3 = z3.multiply(z3).mod(P).multiply(x1).mod(P);
            x2 = aa.multiply(bb).mod(P);
            BigInteger t2 = A24.multiply(e).mod(P);
            z2 = e.multiply(aa.add(t2)).mod(P);
        }
        if (swap != 0) {
            BigInteger tmp = x2; x2 = x3; x3 = tmp;
            tmp = z2; z2 = z3; z3 = tmp;
        }
        BigInteger result = x2.multiply(z2.modInverse(P)).mod(P);
        return bigToLe(result);
    }

    private static BigInteger leToBig(byte[] le) {
        byte[] be = new byte[le.length + 1];
        for (int i = 0; i < le.length; i++) {
            be[le.length - i] = le[i];
        }
        return new BigInteger(be);
    }

    private static byte[] bigToLe(BigInteger v) {
        byte[] be = v.toByteArray();
        byte[] le = new byte[32];
        for (int i = 0; i < 32; i++) {
            int idx = be.length - 1 - i;
            le[i] = idx >= 0 ? be[idx] : 0;
        }
        return le;
    }
}
