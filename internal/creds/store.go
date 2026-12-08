// Package creds 承载登录 Cookie、多账号索引与各类系统凭据条目。
//
// Rust 版把这些数据放在 keyring 3.6.3 的系统凭据库里；迁移后的物理条目由
// mygo.Secrets 决定（Windows target 为 {service}/{account}，macOS 与 Linux 用
// service/account 作为钥匙串/Secret Service 属性）。旧条目在首次读取时尽力迁移
// （所有公开构造函数，含注入式，都会启用迁移；测试二进制默认关闭对真实凭据库的
// 旧布局访问），失败按「未登录 / 未配置」处理，绝不让启动失败，也绝不把凭据原文
// 写进日志或错误文案。
package creds

import "github.com/egoist/mygo"

// SecretStore 是单个 service 下的凭据条目存取器，key 即 Rust keyring 的 account。
// 业务逻辑只面向本接口，测试与旧布局迁移可以替换实现。
type SecretStore interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

// myGoStore 把 SecretStore 落到 mygo.Secrets。每次调用重新取 Service 模块，
// 开销可忽略，也避免在包里缓存宿主的全局状态。
type myGoStore struct{ service string }

func newMyGoStore(service string) *myGoStore { return &myGoStore{service: service} }

func (s *myGoStore) Get(key string) ([]byte, error) {
	return mygo.Secrets.Service(s.service).Get(key)
}

func (s *myGoStore) Set(key string, value []byte) error {
	return mygo.Secrets.Service(s.service).Set(key, value)
}

func (s *myGoStore) Delete(key string) error {
	return mygo.Secrets.Service(s.service).Delete(key)
}
