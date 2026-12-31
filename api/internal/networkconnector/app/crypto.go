package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
)

// SecretKeySize AES-256 主密钥长度（字节）。
const SecretKeySize = 32

// EncryptSecret 使用 AES-256-GCM 加密节点密钥，输出 nonce || ciphertext（含认证标签）。
// 主密钥 key 必须为 32 字节（来自 NETWORK_CONNECTOR_SECRET_KEY，base64 解码后）。
func EncryptSecret(key, plaintext []byte) ([]byte, error) {
	if len(key) != SecretKeySize {
		return nil, fmt.Errorf("network connector secret key must be %d bytes (base64-encoded 32 bytes)", SecretKeySize)
	}
	if len(plaintext) == 0 {
		return nil, errors.New("plaintext secret is empty")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(nonce)+len(plaintext)+gcm.Overhead())
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, nil)
	return out, nil
}

// DecryptSecret 解密 EncryptSecret 的输出；主密钥错误或密文被篡改时返回错误。
func DecryptSecret(key, ciphertext []byte) ([]byte, error) {
	if len(key) != SecretKeySize {
		return nil, fmt.Errorf("network connector secret key must be %d bytes (base64-encoded 32 bytes)", SecretKeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("encrypted secret is malformed")
	}
	nonce := ciphertext[:gcm.NonceSize()]
	payload := ciphertext[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, payload, nil)
	if err != nil {
		return nil, errors.New("decrypt node secret failed")
	}
	return plain, nil
}

// ValidSecretKey 判断主密钥是否已正确配置（32 字节）。
func ValidSecretKey(key []byte) bool { return len(key) == SecretKeySize }
