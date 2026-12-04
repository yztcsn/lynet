package com.lynet.android;

import android.content.Context;
import android.content.SharedPreferences;
import android.util.Base64;

import org.json.JSONObject;

import java.security.SecureRandom;

/** Stores server settings and the persistent node identity (matching identity.json). */
final class Prefs {
    private static final String NAME = "lynet";
    private final SharedPreferences sp;

    Prefs(Context ctx) {
        sp = ctx.getSharedPreferences(NAME, Context.MODE_PRIVATE);
    }

    String server() { return sp.getString("server", "YOUR_SERVER_IP:7788"); }
    void server(String v) { sp.edit().putString("server", v).apply(); }

    String name() { return sp.getString("name", ""); }
    void name(String v) { sp.edit().putString("name", v).apply(); }

    String get(String key, String def) { return sp.getString(key, def); }
    void put(String key, String value) { sp.edit().putString(key, value).apply(); }

    /** Last heartbeat-server migration applied by this client. */
    String migrationTarget() { return sp.getString("migration_target", ""); }
    void migrationTarget(String v) { sp.edit().putString("migration_target", v).apply(); }
    long migrationSeq() { return sp.getLong("migration_seq", 0L); }
    void migrationSeq(long v) { sp.edit().putLong("migration_seq", v).apply(); }

    /** Persistent node ownership token issued by the server. */
    String token() { return sp.getString("token", ""); }
    void token(String v) { sp.edit().putString("token", v).apply(); }

    /** Load or create the 16-hex-char node ID + X25519 keypair. */
    Identity identity() {
        String id = sp.getString("node_id", "");
        String privB64 = sp.getString("privkey", "");
        try {
            if (id.length() == 16 && !privB64.isEmpty()) {
                byte[] priv = Base64.decode(privB64, Base64.DEFAULT);
                byte[] pub = X25519.publicKey(priv);
                return new Identity(id, priv, pub);
            }
        } catch (Exception ignored) {}

        byte[] priv = X25519.generatePrivateKey();
        byte[] pub = X25519.publicKey(priv);
        byte[] idBytes = new byte[8];
        new SecureRandom().nextBytes(idBytes);
        id = Proto.hex(idBytes);
        sp.edit()
                .putString("node_id", id)
                .putString("privkey", Base64.encodeToString(priv, Base64.DEFAULT))
                .putString("pubkey", Base64.encodeToString(pub, Base64.DEFAULT))
                .apply();
        return new Identity(id, priv, pub);
    }

    void clearIdentity() {
        sp.edit().remove("node_id").remove("privkey").remove("pubkey").apply();
    }

    static final class Identity {
        final String idHex;
        final byte[] id;
        final byte[] priv;
        final byte[] pub;
        final String pubB64;

        Identity(String idHex, byte[] priv, byte[] pub) {
            this.idHex = idHex;
            this.id = Proto.unhex(idHex);
            this.priv = priv;
            this.pub = pub;
            this.pubB64 = Base64.encodeToString(pub, Base64.DEFAULT);
        }
    }
}
