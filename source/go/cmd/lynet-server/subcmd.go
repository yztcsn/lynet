package main

// isSubcommand 判断第一个参数是否为管理子命令（否则按服务端模式运行）。
func isSubcommand(s string) bool {
	switch s {
	case "status", "nodes", "start", "stop", "restart", "logs", "run", "version", "-v", "--version", "help", "-h", "--help":
		return true
	}
	return false
}
