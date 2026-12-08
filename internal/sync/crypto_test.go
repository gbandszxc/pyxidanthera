package sync

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"testing"
)

// testIterations 是测试用低迭代口令派生，避免每次加解密都跑 60 万次 PBKDF2。
const testIterations uint32 = 1_000

const testPassphrase = "correct horse battery staple"

func samplePlaintext() []byte {
	return []byte(`{"version":1,"exported_at":"2026-01-01T00:00:00.000000Z","history":[{"work_id":1,"kind":"illust"}],"accounts":null}`)
}

func TestProductionRoundtrip(t *testing.T) {
	plaintext := samplePlaintext()
	packed, err := Encrypt(testPassphrase, plaintext)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	// 头部形状：magic + 固定迭代次数
	if string(packed[:8]) != Magic {
		t.Fatalf("magic = %q", packed[:8])
	}
	if got := binary.LittleEndian.Uint32(packed[8:12]); got != Iterations {
		t.Fatalf("iterations = %d, want %d", got, Iterations)
	}
	if len(packed) <= HeaderLen+TagLen {
		t.Fatalf("包长度 %d 过短", len(packed))
	}
	restored, err := Decrypt(testPassphrase, packed)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	if !bytes.Equal(restored, plaintext) {
		t.Fatalf("往返不一致: %q", restored)
	}

	// 每次加密的 salt / nonce 必须不同
	again, err := Encrypt(testPassphrase, plaintext)
	if err != nil {
		t.Fatalf("二次加密失败: %v", err)
	}
	if bytes.Equal(packed[12:HeaderLen], again[12:HeaderLen]) {
		t.Fatal("两次加密的 salt/nonce 相同")
	}
}

func TestWrongPassphraseFails(t *testing.T) {
	packed, err := encryptWithIterations(testPassphrase, samplePlaintext(), testIterations)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	_, decryptErr := Decrypt("wrong passphrase", packed)
	mustCode(t, decryptErr, CodeDecryptFailed)
	if decryptErr.Message != "同步包解密失败，请检查同步口令" {
		t.Fatalf("错误文案 = %q", decryptErr.Message)
	}
}

// 头部任一字节篡改都必须失败（每次仍在合法迭代次数范围内也仍然失败）。
func TestTamperedHeaderByteFails(t *testing.T) {
	packed, err := encryptWithIterations(testPassphrase, samplePlaintext(), testIterations)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	for index := range HeaderLen {
		tampered := append([]byte(nil), packed...)
		tampered[index] ^= 0x01
		_, decryptErr := Decrypt(testPassphrase, tampered)
		if decryptErr == nil || decryptErr.Code != CodeDecryptFailed {
			t.Fatalf("头部第 %d 字节被篡改后错误码 = %v", index, decryptErr)
		}
	}
	// 密文 / tag 篡改同样失败
	tampered := append([]byte(nil), packed...)
	tampered[len(tampered)-1] ^= 0x01
	_, decryptErr := Decrypt(testPassphrase, tampered)
	mustCode(t, decryptErr, CodeDecryptFailed)
}

// 截断（含只剩头部）与空输入都按解密失败处理，且不回显底层错误。
func TestTruncatedOrEmptyFails(t *testing.T) {
	packed, err := encryptWithIterations(testPassphrase, samplePlaintext(), testIterations)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	for _, length := range []int{0, 1, HeaderLen - 1, HeaderLen, HeaderLen + TagLen - 1, len(packed) - 1} {
		_, decryptErr := Decrypt(testPassphrase, packed[:length])
		if decryptErr == nil || decryptErr.Code != CodeDecryptFailed {
			t.Fatalf("长度 %d 未按解密失败处理: %v", length, decryptErr)
		}
	}

	bad := append([]byte(nil), packed...)
	bad[0] = 'X'
	_, decryptErr := Decrypt(testPassphrase, bad)
	mustCode(t, decryptErr, CodeDecryptFailed)

	// 迭代次数为 0 / 超上限：参数异常直接失败，不做昂贵的口令派生
	for _, iterations := range []uint32{0, ^uint32(0)} {
		tampered := append([]byte(nil), packed...)
		binary.LittleEndian.PutUint32(tampered[8:12], iterations)
		_, decryptErr := Decrypt(testPassphrase, tampered)
		mustCode(t, decryptErr, CodeDecryptFailed)
	}
}

func TestEmptyPassphraseIsRejected(t *testing.T) {
	// 空口令在 service 层已被替换为内置默认口令；到达这里即调用方不变量破坏。
	if _, err := Encrypt("", []byte("x")); err == nil || err.Code != CodeInternal {
		t.Fatalf("空口令加密错误 = %v", err)
	}
	if _, err := Decrypt("", []byte("0123456789")); err == nil || err.Code != CodeInternal {
		t.Fatalf("空口令解密错误 = %v", err)
	}
}

// 用 Node/OpenSSL 独立实现按 Rust 布局生成的固定向量，证明 Go 侧能解密
// 既有客户端（Rust aes-gcm/pbkdf2）产生的云端包，而不只是自恰往返。
// 向量生成：PBKDF2-HMAC-SHA256 + AES-256-GCM，AAD = magic||iterations LE||salt。
func TestDecryptsForeignImplementationVectors(t *testing.T) {
	const plaintext = `{"version":1,"exported_at":"2026-01-01T00:00:00.000000Z","history":[],"accounts":null,"saucenao_api_key":null}`
	cases := []struct {
		name       string
		passphrase string
		packed     string
		iterations uint32
	}{
		{
			name:       "低迭代",
			passphrase: "fixture-passphrase",
			packed:     "UFRTWU5DMDHoAwAAABEiM0RVZneImaq7zN3u/wARIjNEVWZ3iJmqu7CWHKiDLeOCcOluGRsfmwzSvG77Bxo1+3PJoZ3EynI6ivDRwP+nksAQV2OChenHHM5M72pH5xz7dWm3uu79YbAMRjkY4LEZb7vNpfk+lb3Swy1npoMNKVrp1zOrgdwYvXpAr0HMm3XKGsNNJvYebI6InCRhdhgqgcuRbOZCrA==",
			iterations: 1000,
		},
		{
			name:       "生产迭代与默认口令",
			passphrase: "pixiv-tool:default-sync-passphrase:v1",
			packed:     "UFRTWU5DMDHAJwkA/+7dzLuqmYh3ZlVEMyIRAKq7zN3u/wARIjNEVfLJhHypsBc55zgEHXFJuTLxwQdro90FgK3q1Sb4gc514f74UKAHN90cG/Q6Tzg0um6+zeZGqTen1Qyhv+V3DdIHdeUmtS2WKzL4rp40zl3sJnGuvqvfjI1ea729VhvoIJ9z3SxuVT18vsGsnPTAr3r4KfWP8XDMNuDSDDWXnw==",
			iterations: 600_000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := base64.StdEncoding.DecodeString(tc.packed)
			if err != nil {
				t.Fatalf("向量解码失败: %v", err)
			}
			if got := binary.LittleEndian.Uint32(data[8:12]); got != tc.iterations {
				t.Fatalf("向量迭代次数 = %d，期望 %d", got, tc.iterations)
			}
			out, decryptErr := Decrypt(tc.passphrase, data)
			if decryptErr != nil {
				t.Fatalf("解密外部向量失败: %v", decryptErr)
			}
			if string(out) != plaintext {
				t.Fatalf("明文 = %q", out)
			}
		})
	}
}
