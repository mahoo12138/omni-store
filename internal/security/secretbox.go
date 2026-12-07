package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const encryptedSecretPrefix = "enc:v1:"

// SecretBox 封装主密钥加载与 AES-256-GCM 静态加密，供 S3 凭据、SSO client_secret 等敏感字段共用。
// 主密钥优先取配置注入的 OMNISTORE_MASTER_KEY；未配置时在 <dataDir>/keys/s3-master.key 自动持久化。
type SecretBox struct {
	dataDir    string
	configured string
}

// NewSecretBox 创建主密钥加解密器。
func NewSecretBox(dataDir, configuredMasterKey string) *SecretBox {
	return &SecretBox{
		dataDir:    strings.TrimSpace(dataDir),
		configured: strings.TrimSpace(configuredMasterKey),
	}
}

// IsEncryptedSecret 判断字符串是否已采用 SecretBox 密文格式存储。
func IsEncryptedSecret(value string) bool {
	return strings.HasPrefix(value, encryptedSecretPrefix)
}

// MasterKey 返回 32 字节 AES-256 主密钥；未通过环境变量提供时在数据目录 keys/ 下原子生成并收紧权限为 0600。
func (b *SecretBox) MasterKey() ([]byte, error) {
	if b == nil {
		return nil, fmt.Errorf("未配置密钥管理器")
	}
	if b.configured != "" {
		return DecodeMasterKey(b.configured)
	}
	if b.dataDir == "" {
		return nil, fmt.Errorf("未配置主密钥且 data.dir 为空")
	}
	keyDir := filepath.Join(b.dataDir, "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建密钥目录失败: %w", err)
	}
	keyPath := filepath.Join(keyDir, "s3-master.key")
	if data, err := os.ReadFile(keyPath); err == nil {
		if err := os.Chmod(keyPath, 0o600); err != nil {
			return nil, fmt.Errorf("收紧 master key 权限失败: %w", err)
		}
		return DecodeMasterKey(strings.TrimSpace(string(data)))
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("读取 master key 失败: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		data, readErr := os.ReadFile(keyPath)
		if readErr != nil {
			return nil, readErr
		}
		return DecodeMasterKey(strings.TrimSpace(string(data)))
	}
	if err != nil {
		return nil, fmt.Errorf("创建 master key 失败: %w", err)
	}
	if _, err := f.WriteString(encoded); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return key, nil
}

// DecodeMasterKey 解析 32 字节主密钥（支持标准/URL Base64、Hex 或 32 字节原文）。
func DecodeMasterKey(value string) ([]byte, error) {
	decoders := []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString,
		base64.RawStdEncoding.DecodeString,
		base64.RawURLEncoding.DecodeString,
		hex.DecodeString,
	}
	for _, decode := range decoders {
		if key, err := decode(value); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	if len(value) == 32 {
		return []byte(value), nil
	}
	return nil, fmt.Errorf("OMNISTORE_MASTER_KEY 必须解码为 32 字节（建议使用 base64）")
}

// EncryptRaw 使用 AES-256-GCM 加密明文并返回独立的密文与 nonce（供 S3 凭据双列存储使用）。
func (b *SecretBox) EncryptRaw(aad, plaintext string) ([]byte, []byte, error) {
	key, err := b.MasterKey()
	if err != nil {
		return nil, nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return gcm.Seal(nil, nonce, []byte(plaintext), []byte(aad)), nonce, nil
}

// DecryptRaw 解密由 EncryptRaw 生成的密文与 nonce。
func (b *SecretBox) DecryptRaw(aad string, ciphertext, nonce []byte) (string, error) {
	key, err := b.MasterKey()
	if err != nil {
		return "", err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, []byte(aad))
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

// EncryptString 将明文加密为单列文本格式 enc:v1:<base64(nonce)>:<base64(ciphertext)>。
func (b *SecretBox) EncryptString(aad, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	ciphertext, nonce, err := b.EncryptRaw(aad, plaintext)
	if err != nil {
		return "", err
	}
	return encryptedSecretPrefix +
		base64.RawStdEncoding.EncodeToString(nonce) + ":" +
		base64.RawStdEncoding.EncodeToString(ciphertext), nil
}

// DecryptString 解密单列密文；若输入不带 enc:v1: 前缀则按历史明文兼容返回 wasPlaintext=true。
func (b *SecretBox) DecryptString(aad, stored string) (plaintext string, wasPlaintext bool, err error) {
	if stored == "" {
		return "", false, nil
	}
	if !IsEncryptedSecret(stored) {
		return stored, true, nil
	}
	body := strings.TrimPrefix(stored, encryptedSecretPrefix)
	noncePart, ctPart, ok := strings.Cut(body, ":")
	if !ok || noncePart == "" || ctPart == "" {
		return "", false, fmt.Errorf("密文格式无效")
	}
	nonce, err := base64.RawStdEncoding.DecodeString(noncePart)
	if err != nil {
		return "", false, fmt.Errorf("解析密文 nonce 失败: %w", err)
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(ctPart)
	if err != nil {
		return "", false, fmt.Errorf("解析密文载荷失败: %w", err)
	}
	plain, err := b.DecryptRaw(aad, ciphertext, nonce)
	if err != nil {
		return "", false, fmt.Errorf("解密密钥失败（请检查 OMNISTORE_MASTER_KEY 或密钥文件）: %w", err)
	}
	return plain, false, nil
}

// DeriveSubkey 基于主密钥派生按用途隔离的 32 字节子密钥（如 HMAC Cookie 签名密钥）。
func (b *SecretBox) DeriveSubkey(purpose string) ([]byte, error) {
	master, err := b.MasterKey()
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, master)
	_, _ = mac.Write([]byte("omnistore:subkey:v1:" + purpose))
	return mac.Sum(nil), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
