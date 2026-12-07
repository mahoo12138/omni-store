package security

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestSecretBoxEncryptDecryptAndAADBinding(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
	box := NewSecretBox(t.TempDir(), key)

	sealed, err := box.EncryptString("github", "super-secret-token")
	if err != nil {
		t.Fatalf("EncryptString: %v", err)
	}
	if !IsEncryptedSecret(sealed) || strings.Contains(sealed, "super-secret-token") {
		t.Fatalf("unexpected sealed format: %q", sealed)
	}

	plain, wasPlain, err := box.DecryptString("github", sealed)
	if err != nil || wasPlain || plain != "super-secret-token" {
		t.Fatalf("DecryptString=%q wasPlain=%v err=%v", plain, wasPlain, err)
	}

	// 错误的 AAD（跨提供商替换密文）必须解密失败。
	if _, _, err := box.DecryptString("casdoor", sealed); err == nil {
		t.Fatal("expected AAD mismatch to fail decryption")
	}

	// 兼容旧明文记录。
	legacyPlain, wasPlain, err := box.DecryptString("github", "legacy-plaintext")
	if err != nil || !wasPlain || legacyPlain != "legacy-plaintext" {
		t.Fatalf("legacy decrypt=%q wasPlain=%v err=%v", legacyPlain, wasPlain, err)
	}
}
