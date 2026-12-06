//go:build windows

package node

import (
	"strings"
	"testing"
)

func TestBuildUpdateScriptKillsAllInstancesAndChecksMove(t *testing.T) {
	script := buildUpdateScript(
		`C:\Program Files\lynet\.lynet-pkg-123`,
		`C:\Program Files\lynet\lynet.exe`,
		`C:\Program Files\lynet\.lynet-update-seq`,
		`C:\Program Files\lynet\.lynet-update-error.log`,
		[]string{`C:\Program Files\lynet\lynet.exe`, `-config`, `C:\ProgramData\lynet\lynet.json`, `run`},
		11,
	)
	for _, want := range []string{
		`taskkill /F /IM lynet.exe`,
		`move /Y "%NEW%" "%EXE%" >"%LOG%" 2>&1`,
		`if not errorlevel 1 goto moved`,
		`if %RETRY% GEQ 5 goto failed`,
		`echo 11>"%SEQFILE%"`,
		`del /Q "%~dp0.lynet-pkg-*"`,
		`tasklist /FI "IMAGENAME eq lynet.exe"`,
		`if errorlevel 1 goto start_it`,
		`start "" "%EXE%" -config C:\ProgramData\lynet\lynet.json run`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("脚本缺少关键步骤 %q\n%s", want, script)
		}
	}
	// 关键顺序：先杀进程，再 move，成功后才写 seq，最后才拉起。
	kill := strings.Index(script, "taskkill /F /IM lynet.exe")
	move := strings.Index(script, `move /Y "%NEW%"`)
	seq := strings.Index(script, `echo 11>"%SEQFILE%"`)
	start := strings.Index(script, `start "" "%EXE%"`)
	if !(kill < move && move < seq && seq < start) {
		t.Fatalf("步骤顺序错误: kill=%d move=%d seq=%d start=%d", kill, move, seq, start)
	}
}
