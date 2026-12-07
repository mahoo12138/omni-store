package security

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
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

	// 空字符串原样返回。
	if out, err := box.EncryptString("github", ""); err != nil || out != "" {
		t.Fatalf("EncryptString empty=%q err=%v", out, err)
	}
	if out, wasPlain, err := box.DecryptString("github", ""); err != nil || wasPlain || out != "" {
		t.Fatalf("DecryptString empty=%q wasPlain=%v err=%v", out, wasPlain, err)
	}

	// 畸形密文必须拒绝。
	for _, bad := range []string{
		"enc:v1:missing-colon",
		"enc:v1::ct",
		"enc:v1:!!!:ct",
		"enc:v1:" + base64.RawStdEncoding.EncodeToString(make([]byte, 12)) + ":!!!",
	} {
		if _, _, err := box.DecryptString("github", bad); err == nil {
			t.Fatalf("expected malformed ciphertext %q to fail", bad)
		}
	}
}

func TestSecretBoxMasterKeyPersistenceAndDeriveSubkey(t *testing.T) {
	dataDir := t.TempDir()
	box := NewSecretBox(dataDir, "")

	key1, err := box.MasterKey()
	if err != nil || len(key1) != 32 {
		t.Fatalf("first MasterKey len=%d err=%v", len(key1), err)
	}
	keyPath := filepath.Join(dataDir, "keys", "s3-master.key")
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("expected generated key file: %v", err)
	}
	key2, err := box.MasterKey()
	if err != nil || !bytes.Equal(key1, key2) {
		t.Fatalf("reloaded MasterKey mismatch err=%v", err)
	}

	subA1, err := box.DeriveSubkey("sso-flow")
	if err != nil || len(subA1) != 32 {
		t.Fatalf("DeriveSubkey(sso-flow) len=%d err=%v", len(subA1), err)
	}
	subA2, err := box.DeriveSubkey("sso-flow")
	if err != nil || !bytes.Equal(subA1, subA2) {
		t.Fatalf("DeriveSubkey not deterministic")
	}
	subB, err := box.DeriveSubkey("other-purpose")
	if err != nil || bytes.Equal(subA1, subB) {
		t.Fatalf("DeriveSubkey should isolate by purpose")
	}

	// 错误配置校验。
	var nilBox *SecretBox
	if _, err := nilBox.MasterKey(); err == nil {
		t.Fatal("expected nil SecretBox to fail")
	}
	if _, err := NewSecretBox("", "").MasterKey(); err == nil {
		t.Fatal("expected empty dataDir & key to fail")
	}
	if _, err := NewSecretBox("", "short").DeriveSubkey("test"); err == nil {
		t.Fatal("expected invalid master key to fail DeriveSubkey")
	}
}

func TestDecodeMasterKeyFormats(t *testing.T) {
	raw := bytes.Repeat([]byte{0xAB}, 32)
	valid := []string{
		base64.StdEncoding.EncodeToString(raw),
		base64.RawStdEncoding.EncodeToString(raw),
		base64.RawURLEncoding.EncodeToString(raw),
		hex.EncodeToString(raw),
		strings.Repeat("k", 32),
	}
	for _, v := range valid {
		got, err := DecodeMasterKey(v)
		if err != nil || len(got) != 32 {
			t.Fatalf("DecodeMasterKey(%q) len=%d err=%v", v, len(got), err)
		}
	}
	if _, err := DecodeMasterKey("too-short"); err == nil {
		t.Fatal("expected invalid key length to fail")
	}
}
