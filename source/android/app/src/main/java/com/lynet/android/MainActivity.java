package com.lynet.android;

import android.Manifest;
import android.app.Activity;
import android.content.ComponentName;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.net.VpnService;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.graphics.Color;
import android.graphics.drawable.GradientDrawable;
import android.provider.Settings;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/** Main configuration screen. Works on both phones and tablets. */
public class MainActivity extends Activity {
    private static final int REQ_VPN = 100;
    private static final int REQ_NOTIFY = 101;
    private EditText edServer, edName, edSecret;
    private TextView tvStatus, tvIp;
    private LinearLayout peersContainer;
    private Button btnConnect;
    private Prefs prefs;
    private final Map<String, View> peerViews = new HashMap<>();

    private static final class PeerHolder {
        TextView name, state, detail, policy;
    }
    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Runnable refresh = new Runnable() {
        @Override public void run() {
            boolean on = LynetVpnService.isRunning();
            btnConnect.setText(on ? "断开连接" : "连接网络");
            String err = LynetVpnService.lastErrorText();
            tvStatus.setText("● 状态: " + LynetVpnService.statusText()
                    + (err != null && !err.isEmpty() ? "\n上次错误: " + err : ""));
            tvIp.setText("虚拟 IP: " + (LynetVpnService.myIp() != null ? LynetVpnService.myIp() : "-")
                    + "    服务器: " + (LynetVpnService.serverOk() ? "已连接" : "未连接"));
            renderPeers(LynetVpnService.peerRows());
            handler.postDelayed(this, 1500);
        }
    };

    /** 按节点逐行渲染卡片，避免长名称/中继名被自动换行挤成一团。 */
    private void renderPeers(List<LynetVpnService.PeerRow> rows) {
        peersContainer.removeAllViews();
        if (rows.isEmpty()) {
            TextView empty = new TextView(this);
            empty.setText("(暂无其他节点)");
            empty.setTextColor(Color.parseColor("#8AA6BF"));
            empty.setTextSize(13);
            empty.setPadding(0, 8, 0, 8);
            peersContainer.addView(empty);
            return;
        }
        for (LynetVpnService.PeerRow row : rows) {
            String key = row.name + "|" + row.ip;
            View v = peerViews.get(key);
            if (v == null) {
                v = buildPeerRow();
                peerViews.put(key, v);
            }
            bindPeerRow(v, row);
            peersContainer.addView(v);
        }
    }

    private View buildPeerRow() {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackgroundResource(R.drawable.tech_card);
        card.setPadding(12, 10, 12, 10);
        LinearLayout.LayoutParams cardLp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        cardLp.bottomMargin = 8;
        card.setLayoutParams(cardLp);

        LinearLayout head = new LinearLayout(this);
        head.setOrientation(LinearLayout.HORIZONTAL);
        head.setGravity(android.view.Gravity.CENTER_VERTICAL);
        TextView name = new TextView(this);
        name.setTextSize(14);
        name.setTextColor(Color.parseColor("#E2F3FF"));
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        name.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView state = new TextView(this);
        state.setTextSize(11);
        state.setPadding(9, 2, 9, 2);
        head.addView(name);
        head.addView(state);

        TextView detail = new TextView(this);
        detail.setTextSize(12);
        detail.setTypeface(android.graphics.Typeface.MONOSPACE);
        detail.setTextColor(Color.parseColor("#8AA6BF"));
        LinearLayout.LayoutParams dLp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        dLp.topMargin = 5;
        detail.setLayoutParams(dLp);

        TextView policy = new TextView(this);
        policy.setTextSize(11);
        policy.setTextColor(Color.parseColor("#3B82F6"));
        LinearLayout.LayoutParams pLp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        pLp.topMargin = 3;
        policy.setLayoutParams(pLp);

        card.addView(head);
        card.addView(detail);
        card.addView(policy);
        PeerHolder h = new PeerHolder();
        h.name = name; h.state = state; h.detail = detail; h.policy = policy;
        card.setTag(h);
        return card;
    }

    private void bindPeerRow(View v, LynetVpnService.PeerRow row) {
        PeerHolder h = (PeerHolder) v.getTag();
        h.name.setText(row.name);
        h.state.setText(row.state);
        boolean relayed = !"-".equals(row.relay);
        String color = relayed ? "#60A5FA" : ("直连".equals(row.state) ? "#22D3EE" : "#F87171");
        GradientDrawable bg = new GradientDrawable();
        bg.setShape(GradientDrawable.RECTANGLE);
        bg.setCornerRadius(8);
        bg.setStroke(1, Color.parseColor(color));
        bg.setColor(Color.parseColor("#10243A"));
        h.state.setBackground(bg);
        h.state.setTextColor(Color.parseColor(color));
        h.detail.setText("IP " + row.ip + "    中继 " + row.relay);
        h.policy.setText("策略 " + row.policy + (row.noRelay ? "   · 不当中继" : ""));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        setContentView(R.layout.activity_main);
        // Android 13+ 需要运行时授权才能显示 VPN 前台服务的「连接中/已连接」通知。
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, REQ_NOTIFY);
        }
        prefs = new Prefs(this);
        edServer = findViewById(R.id.edServer);
        edName = findViewById(R.id.edName);
        edSecret = findViewById(R.id.edSecret);
        tvStatus = findViewById(R.id.tvStatus);
        tvIp = findViewById(R.id.tvIp);
        peersContainer = findViewById(R.id.peersContainer);
        btnConnect = findViewById(R.id.btnConnect);

        edServer.setText(prefs.server());
        edName.setText(prefs.name());
        edSecret.setText(prefs.get("secret", ""));

        btnConnect.setOnClickListener(v -> {
            if (LynetVpnService.isRunning()) {
                LynetVpnService.stop(this);
                Toast.makeText(this, "正在断开", Toast.LENGTH_SHORT).show();
                return;
            }
            String server = edServer.getText().toString().trim();
            if (server.isEmpty()) { Toast.makeText(this, "请输入服务器地址", Toast.LENGTH_SHORT).show(); return; }
            String name = edName.getText().toString().trim();
            String secret = edSecret.getText().toString().trim();
            prefs.server(server); prefs.name(name);
            prefs.get("secret", "");
            getSharedPreferences("lynet", MODE_PRIVATE).edit().putString("secret", secret).apply();

            Intent intent = VpnService.prepare(this);
            if (intent != null) {
                startActivityForResult(intent, REQ_VPN);
            } else {
                doStart(server, name, secret);
            }
        });
        handler.post(refresh);
    }

    private void doStart(String server, String name, String secret) {
        LynetVpnService.start(this, server, name, secret);
        Toast.makeText(this, "正在连接服务器…", Toast.LENGTH_SHORT).show();
    }

    @Override protected void onActivityResult(int req, int res, Intent data) {
        super.onActivityResult(req, res, data);
        if (req == REQ_VPN) {
            if (res == RESULT_OK) {
                doStart(edServer.getText().toString().trim(),
                        edName.getText().toString().trim(),
                        edSecret.getText().toString().trim());
            } else {
                Toast.makeText(this, "需要 VPN 权限才能建立虚拟网卡", Toast.LENGTH_LONG).show();
            }
        }
    }

    @Override protected void onDestroy() {
        handler.removeCallbacks(refresh);
        super.onDestroy();
    }
}
