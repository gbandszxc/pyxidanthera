//go:build windows

package creds

import (
	"fmt"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/egoist/mygo"
	"golang.org/x/sys/windows"
)

// keyring 3.6.3 的 windows-native 后端把凭据的 target 命名为
// "{user}.{service}"（windows.rs:378 附近），用户名写入 account，密码以
// UTF-16LE 无结尾的 blob 写入 Credential Manager。mygo.Secrets 则用
// "{service}/{account}"；这里按旧 target 只读/删除，不写旧布局。
const (
	legacyCredTypeGeneric = 1
	legacyErrorNotFound   = syscall.Errno(1168) // ERROR_NOT_FOUND
)

var (
	legacyAdvapi32    = windows.NewLazySystemDLL("advapi32.dll")
	legacyCredReadW   = legacyAdvapi32.NewProc("CredReadW")
	legacyCredDeleteW = legacyAdvapi32.NewProc("CredDeleteW")
	legacyCredFree    = legacyAdvapi32.NewProc("CredFree")
)

// legacyCredential 对应 CREDENTIALW，布局必须与 CredWriteW/CredReadW 一致。
type legacyCredential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        [2]uint32
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

func legacyTarget(service, account string) string { return account + "." + service }

func legacyRead(service, account string) (string, error) {
	target, err := windows.UTF16PtrFromString(legacyTarget(service, account))
	if err != nil {
		return "", fmt.Errorf("credential manager: target 无效: %w", err)
	}
	var p unsafe.Pointer
	r, _, callErr := legacyCredReadW.Call(
		uintptr(unsafe.Pointer(target)),
		legacyCredTypeGeneric,
		0,
		uintptr(unsafe.Pointer(&p)),
	)
	runtime.KeepAlive(target)
	if r == 0 {
		if callErr == legacyErrorNotFound {
			return "", mygo.ErrSecretNotFound
		}
		return "", fmt.Errorf("credential manager: read: %w", callErr)
	}
	defer legacyCredFree.Call(uintptr(p))

	cred := (*legacyCredential)(p)
	blob := make([]byte, cred.CredentialBlobSize)
	if len(blob) > 0 && cred.CredentialBlob != nil {
		copy(blob, unsafe.Slice(cred.CredentialBlob, cred.CredentialBlobSize))
	}
	text, err := decodeLegacyPassword(blob)
	runtime.KeepAlive(cred)
	if err != nil {
		return "", fmt.Errorf("credential manager: 旧凭据编码无法识别: %w", err)
	}
	return text, nil
}

func legacyDelete(service, account string) error {
	target, err := windows.UTF16PtrFromString(legacyTarget(service, account))
	if err != nil {
		return fmt.Errorf("credential manager: target 无效: %w", err)
	}
	r, _, callErr := legacyCredDeleteW.Call(
		uintptr(unsafe.Pointer(target)),
		legacyCredTypeGeneric,
		0,
	)
	runtime.KeepAlive(target)
	if r == 0 {
		if callErr == legacyErrorNotFound {
			return mygo.ErrSecretNotFound
		}
		return fmt.Errorf("credential manager: delete: %w", callErr)
	}
	return nil
}

// decodeLegacyPassword 严格按 keyring 的 String::from_utf16 语义解码：
// 奇数长度或非法代理对都视为旧条目不可读，而不是猜测成 UTF-8。
func decodeLegacyPassword(blob []byte) (string, error) {
	if len(blob)%2 != 0 {
		return "", fmt.Errorf("blob 字节数为奇数")
	}
	units := make([]uint16, len(blob)/2)
	for i := range units {
		units[i] = uint16(blob[2*i]) | uint16(blob[2*i+1])<<8
	}
	for i := 0; i < len(units); i++ {
		u := units[i]
		switch {
		case u >= 0xD800 && u <= 0xDBFF:
			if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
				return "", fmt.Errorf("blob 含孤立的高代理项")
			}
			i++
		case u >= 0xDC00 && u <= 0xDFFF:
			return "", fmt.Errorf("blob 含孤立的低代理项")
		}
	}
	return string(utf16.Decode(units)), nil
}
