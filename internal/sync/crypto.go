// crypto.go 迁移自 Rust `sync/crypto.rs`：同步包二进制格式与 AES-256-GCM 加解密。
//
// 布局（全部小端）：
//
//	magic "PTSYNC01" (8)
//	iterations u32 LE (4)
//	salt (16)
//	nonce (12)
//	ciphertext + tag (AES-256-GCM)
//
// 密钥：PBKDF2-HMAC-SHA256(口令, salt, iterations, 32)；上传时 iterations 固定
// 600,000。AAD = `magic || iterations LE || salt`（28 字节），把头部参数绑进
// 认证范围——篡改任一头部字节都会让 GCM 认证失败。每次上传都生成新的随机
// salt 与 nonce。解密失败统一返回 `sync_decrypt_failed`，不回显底层错误细节、
// 不泄漏密文片段。

package sync

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"

	"github.com/gbandszxc/pyxidanthera/internal/ipcerr"
)

// Magic 是包魔数。
const Magic = "PTSYNC01"

// Iterations 是上传时使用的 PBKDF2 迭代次数。
const Iterations uint32 = 600_000

// SaltLen 是 salt 长度。
const SaltLen = 16

// NonceLen 是 nonce 长度。
const NonceLen = 12

// HeaderLen 是头部长度 = magic + iterations + salt + nonce。
const HeaderLen = 8 + 4 + SaltLen + NonceLen

// TagLen 是 GCM 认证标签长度。
const TagLen = 16

// maxIterations 是解密时允许的迭代次数上限（防御被构造的超大迭代导致长时间阻塞）。
const maxIterations uint32 = 10_000_000

// deriveKey 由口令与 salt 派生 32 字节密钥。
func deriveKey(passphrase string, salt []byte, iterations uint32) ([]byte, *ipcerr.Error) {
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, int(iterations), 32)
	if err != nil {
		return nil, errInternal("同步包加密失败")
	}
	return key, nil
}

// aad 构造 AAD：`magic || iterations LE || salt`。
func aad(iterations uint32, salt []byte) []byte {
	buf := make([]byte, 0, 8+4+SaltLen)
	buf = append(buf, Magic...)
	buf = binary.LittleEndian.AppendUint32(buf, iterations)
	buf = append(buf, salt...)
	return buf
}

// encryptWithIterations 用给定迭代次数加密（生产入口固定 Iterations；
// 测试用低迭代避免拖慢 CI）。
func encryptWithIterations(passphrase string, plaintext []byte, iterations uint32) ([]byte, *ipcerr.Error) {
	if iterations == 0 {
		return nil, errInternal("同步包加密失败")
	}
	salt := make([]byte, SaltLen)
	nonce := make([]byte, NonceLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, errInternal("同步包加密失败")
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, errInternal("同步包加密失败")
	}

	key, e := deriveKey(passphrase, salt, iterations)
	if e != nil {
		return nil, e
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errInternal("同步包加密初始化失败")
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errInternal("同步包加密初始化失败")
	}

	// 头部与密文共用一段缓冲：Seal 直接追加在 40 字节头之后，避免二次拷贝。
	out := make([]byte, HeaderLen, HeaderLen+len(plaintext)+TagLen)
	copy(out, Magic)
	binary.LittleEndian.PutUint32(out[8:12], iterations)
	copy(out[12:12+SaltLen], salt)
	copy(out[12+SaltLen:HeaderLen], nonce)
	return gcm.Seal(out, nonce, plaintext, aad(iterations, salt)), nil
}

// Encrypt 加密载荷：每次调用生成新的随机 salt / nonce。
//
// 调用方（service）保证口令非空：空串 = 内置默认口令，在解析层替换（ADR 0049）。
func Encrypt(passphrase string, plaintext []byte) ([]byte, *ipcerr.Error) {
	if passphrase == "" {
		return nil, errInternal("加密收到空同步口令")
	}
	return encryptWithIterations(passphrase, plaintext, Iterations)
}

// Decrypt 解密载荷。任何异常（魔数 / 参数 / 截断 / 认证失败）统一为
// `sync_decrypt_failed`。
func Decrypt(passphrase string, data []byte) ([]byte, *ipcerr.Error) {
	// 同 Encrypt：空口令是调用方不变量破坏，非用户可修复错误。
	if passphrase == "" {
		return nil, errInternal("解密收到空同步口令")
	}
	// 头部 + 至少一个 tag 才算一个完整包；不足一律按解密失败处理（不回显长度）。
	if len(data) < HeaderLen+TagLen {
		return nil, errDecryptFailed()
	}
	if string(data[:8]) != Magic {
		return nil, errDecryptFailed()
	}
	iterations := binary.LittleEndian.Uint32(data[8:12])
	if iterations == 0 || iterations > maxIterations {
		return nil, errDecryptFailed()
	}
	salt := data[12 : 12+SaltLen]
	nonce := data[12+SaltLen : HeaderLen]
	ciphertext := data[HeaderLen:]

	key, e := deriveKey(passphrase, salt, iterations)
	if e != nil {
		return nil, errDecryptFailed()
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errDecryptFailed()
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errDecryptFailed()
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad(iterations, salt))
	if err != nil {
		// 不回显 GCM 错误细节，避免任何密文 / 口令线索进入前端文案。
		return nil, errDecryptFailed()
	}
	return plaintext, nil
}
