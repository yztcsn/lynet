//go:build windows

package node

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// buildUpdateScript 生成实际执行替换的批处理。抽成独立函数便于单测核对关键步骤。
func buildUpdateScript(newPath, exePath, seqPath, errLog string, args []string, seq int64) string {
	script := "@echo off\r\n" +
		"setlocal\r\n" +
		"set \"NEW=" + newPath + "\"\r\n" +
		"set \"EXE=" + exePath + "\"\r\n" +
		"set \"SEQFILE=" + seqPath + "\"\r\n" +
		"set \"LOG=" + errLog + "\"\r\n" +
		"set RETRY=0\r\n" +
		":kill\r\n" +
		"taskkill /F /IM lynet.exe >nul 2>&1\r\n" +
		"ping -n 2 127.0.0.1 >nul\r\n" +
		":try_move\r\n" +
		"move /Y \"%NEW%\" \"%EXE%\" >\"%LOG%\" 2>&1\r\n" +
		"if not errorlevel 1 goto moved\r\n" +
		"set /a RETRY+=1\r\n" +
		"if %RETRY% GEQ 5 goto failed\r\n" +
		"goto kill\r\n" +
		":moved\r\n" +
		"echo " + strconv.FormatInt(seq, 10) + ">\"%SEQFILE%\"\r\n" +
		"del /Q \"%~dp0.lynet-pkg-*\" >nul 2>&1\r\n" +
		"if exist \"%LOG%\" del /Q \"%LOG%\" >nul 2>&1\r\n" +
		"tasklist /FI \"IMAGENAME eq lynet.exe\" | findstr /I /C:\"lynet.exe\" >nul\r\n" +
		"if errorlevel 1 goto start_it\r\n" +
		"goto done\r\n" +
		":start_it\r\n" +
		"start \"\" \"%EXE%\""
	for _, a := range args[1:] {
		if strings.ContainsAny(a, " &|<>^\"") {
			a = "\"" + strings.ReplaceAll(a, "\"", "\"\"") + "\""
		}
		script += " " + a
	}
	script += "\r\n" +
		":done\r\n" +
		"del \"%~f0\" >nul 2>&1\r\n" +
		"exit /b 0\r\n" +
		":failed\r\n" +
		"echo Update replace failed after %RETRY% retries, package kept: %NEW% >>\"%LOG%\"\r\n" +
		"del \"%~f0\" >nul 2>&1\r\n" +
		"exit /b 1\r\n"
	return script
}

// replaceAndRestart 在 Windows 上无法覆盖正在运行的 exe，因此写一个批处理，
// 结束本机的全部 lynet.exe 实例（避免多实例占用 exe）后再替换，并只有在
// move 成功时才写入已应用 seq；失败时保留错误日志且不写 seq，让下一轮
// 同 seq 指令可以重试。最后只在没有守护进程已经拉起 lynet 时才主动启动。
func replaceAndRestart(newPath, exePath string, args []string, env []string, seq int64) error {
	dir := filepath.Dir(exePath)
	bat := filepath.Join(dir, ".lynet-update.bat")
	seqPath := filepath.Join(dir, ".lynet-update-seq")
	errLog := filepath.Join(dir, ".lynet-update-error.log")

	script := buildUpdateScript(newPath, exePath, seqPath, errLog, args, seq)
	if err := os.WriteFile(bat, []byte(script), 0o600); err != nil {
		return fmt.Errorf("写更新脚本失败: %w", err)
	}
	cmd := exec.Command("cmd", "/c", bat)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动更新脚本失败: %w", err)
	}
	time.Sleep(200 * time.Millisecond)
	os.Exit(0)
	return nil
}
