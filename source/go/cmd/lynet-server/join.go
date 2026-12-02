package main

// openJoin 表示是否允许客户端只凭服务器地址自动领取网络密钥（默认开启）。
func (s *server) openJoin() bool {
	if s.cfg.OpenJoin == nil {
		return true
	}
	return *s.cfg.OpenJoin
}
