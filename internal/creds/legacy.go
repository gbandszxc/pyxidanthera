package creds

import (
	"errors"
	"flag"
	"os"
	"strings"

	"github.com/egoist/mygo"
)

// legacyStore 是 keyring 3.6.3 旧布局的只读入口。delete 只用于迁移成功后的
// 清理；清理失败不影响新布局的可用性。
//
// 平台映射（逐字对照 Rust 与 keyring 3.6.3 源码）：
//   - Windows：target "{account}.{service}"（keyring windows.rs:378）
//   - macOS：登录钥匙串 kSecAttrService=service、kSecAttrAccount=account，
//     与 mygo 相同，旧条目天然可读
//   - Linux：Secret Service 属性 service/username（keyring secret_service.rs:243-249）
type legacyStore interface {
	read(service, account string) (string, error)
	delete(service, account string) error
}

// legacyAccessOverride 供迁移测试显式打开旧布局访问（nil = 按运行环境判断）。
var legacyAccessOverride *bool

// legacyAccessAllowed 报告是否允许访问真实系统凭据库里的旧布局条目。
//
// 任何测试二进制（不限于本包）里调用方注入的 SecretStore 多半是内存 fake：
// 若照常读旧条目，会把用户真实的 Cookie / 密码搬进 fake 并删除原件。因此
// 在任何 go test 进程里默认关闭，只有本包的迁移测试显式打开且只访问随机
// 测试 service。生产二进制恒为开启。
func legacyAccessAllowed() bool {
	if legacyAccessOverride != nil {
		return *legacyAccessOverride
	}
	return !inTestBinary()
}

// inTestBinary 判断当前进程是否由 go test 构建：测试主函数会注册 -test.*
// 标志（调用点位于测试运行期，注册已完成），且可执行文件名以 .test 结尾。
func inTestBinary() bool {
	return flag.Lookup("test.v") != nil || strings.HasSuffix(os.Args[0], ".test")
}

// 平台实现经变量转发：迁移测试据此把公开构造函数装配出的旧布局读取重定向
// 到随机测试 service，从而在真实 syscall 路径上验证完整迁移链路。
var (
	legacyReadFor   = legacyRead
	legacyDeleteFor = legacyDelete
)

// platformLegacy 把旧布局访问交给各平台实现（见 legacy_*.go）。所有构造函数
// （含注入式）都装配它，保证集成装配走 With 时旧凭据同样能被迁移。
type platformLegacy struct{}

func (platformLegacy) read(service, account string) (string, error) {
	if !legacyAccessAllowed() {
		return "", mygo.ErrSecretNotFound
	}
	return legacyReadFor(service, account)
}

func (platformLegacy) delete(service, account string) error {
	if !legacyAccessAllowed() {
		return nil
	}
	return legacyDeleteFor(service, account)
}

// isNotFound 统一判断两个实现（mygo 后端与旧布局读取）的「条目不存在」。
func isNotFound(err error) bool { return errors.Is(err, mygo.ErrSecretNotFound) }
