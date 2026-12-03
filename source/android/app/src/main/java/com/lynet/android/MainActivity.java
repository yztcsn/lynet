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
import android.provider.Settings;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.TextView;
import android.widget.Toast;

/** Main configuration screen. Works on both phones and tablets. */
public class MainActivity extends Activity {
    private static final int REQ_VPN = 100;
    private static final int REQ_NOTIFY = 101;
    private EditText edServer, edName, edSecret;
    private TextView tvStatus, tvIp, tvPeers;
    private Button btnConnect;
    private Prefs prefs;
    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Runnable refresh = new Runnable() {
        @Override public void run() {
            boolean on = LynetVpnService.isRunning();
            btnConnect.setText(on ? "断开连接" : "连接网络");
            String err = LynetVpnService.lastErrorText();
            tvStatus.setText("状态: " + LynetVpnService.statusText()
                    + (err != null && !err.isEmpty() ? "\n上次错误: " + err : ""));
            tvIp.setText("虚拟 IP: " + (LynetVpnService.myIp() != null ? LynetVpnService.myIp() : "-")
                    + "    服务器: " + (LynetVpnService.serverOk() ? "已连接" : "未连接"));
            StringBuilder sb = new StringBuilder("节点列表:\n");
            java.util.List<String> peers = LynetVpnService.peerList();
            if (peers.isEmpty()) sb.append("  (暂无其他节点)\n");
            else for (String p : peers) sb.append("  ").append(p).append("\n");
            tvPeers.setText(sb.toString());
            handler.postDelayed(this, 1500);
        }
    };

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
        tvPeers = findViewById(R.id.tvPeers);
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
