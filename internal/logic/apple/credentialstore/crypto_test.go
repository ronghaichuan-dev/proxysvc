package credentialstore

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
)

// setFileMasterKey 为本测试设置固定的 32 字节文件加密主密钥。
func setFileMasterKey(t *testing.T) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	t.Setenv(consts.AppleAgentFileMasterEnv, base64.StdEncoding.EncodeToString(key))
}

// readFileContent 读取落盘文件内容，用于断言私钥没有明文出现。
func readFileContent(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file failed: %v", err)
	}
	return string(data)
}

func TestAgentKeyStoreEncryptsSecretAtRest(t *testing.T) {
	setFileMasterKey(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "keys.json")

	store, err := NewAgentKeyStore(path)
	if err != nil {
		t.Fatalf("NewAgentKeyStore failed: %v", err)
	}
	if err := store.Put(ctx, 7, "key-1", "super-secret-value"); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	raw := readFileContent(t, path)
	if strings.Contains(raw, "super-secret-value") {
		t.Fatal("agent secret was written in plaintext")
	}
	if !strings.Contains(raw, `"algorithm":"AES-256-GCM"`) {
		t.Fatalf("encrypted envelope is missing: %s", raw)
	}

	reloaded, err := NewAgentKeyStore(path)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	got, err := reloaded.Resolve(ctx, 7, "key-1")
	if err != nil || got != "super-secret-value" {
		t.Fatalf("reloaded Resolve got=%q err=%v", got, err)
	}
}

func TestAgentKeyStoreMigratesPlaintextFile(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "keys.json")
	t.Setenv(consts.AppleAgentFileMasterEnv, "")

	store, err := NewAgentKeyStore(path)
	if err != nil {
		t.Fatalf("NewAgentKeyStore failed: %v", err)
	}
	if err := store.Put(ctx, 7, "key-1", "legacy-secret"); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if raw := readFileContent(t, path); !strings.Contains(raw, "legacy-secret") {
		t.Fatal("expected legacy plaintext file")
	}

	setFileMasterKey(t)
	reloaded, err := NewAgentKeyStore(path)
	if err != nil {
		t.Fatalf("reload with master key failed: %v", err)
	}
	if raw := readFileContent(t, path); strings.Contains(raw, "legacy-secret") {
		t.Fatal("plaintext file was not migrated to encrypted envelope")
	}
	got, err := reloaded.Resolve(ctx, 7, "key-1")
	if err != nil || got != "legacy-secret" {
		t.Fatalf("migrated Resolve got=%q err=%v", got, err)
	}
}

func TestAgentKeyStoreRejectsInvalidMasterKey(t *testing.T) {
	t.Setenv(consts.AppleAgentFileMasterEnv, "not-base64")
	if _, err := NewAgentKeyStore(filepath.Join(t.TempDir(), "keys.json")); err == nil {
		t.Fatal("expected invalid master key to fail")
	}
}

func TestFileStoreEncryptsCredentialAtRest(t *testing.T) {
	setFileMasterKey(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "credentials.json")
	ref := &appleapi.AccountRef{
		OrgId:       "ORG1",
		AdAccountId: "ACT1",
		Purpose:     consts.PurposeAppleAds,
	}
	accountInfo := `{"private_key":"TOP-SECRET"}`

	store, err := NewFileStore(path)
	if err != nil {
		t.Fatalf("NewFileStore failed: %v", err)
	}
	if err := store.Put(ctx, 7, ref, accountInfo); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if raw := readFileContent(t, path); strings.Contains(raw, "TOP-SECRET") {
		t.Fatal("credential was written in plaintext")
	}

	reloaded, err := NewFileStore(path)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	got, err := reloaded.Get(ctx, 7, ref)
	if err != nil || got != accountInfo {
		t.Fatalf("reloaded Get got=%q err=%v", got, err)
	}
}
