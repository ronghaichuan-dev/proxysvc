package credentialstore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAgentKeyStorePutResolveAndReload(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "keys.json")

	store, err := NewAgentKeyStore(path)
	if err != nil {
		t.Fatalf("NewAgentKeyStore failed: %v", err)
	}
	if err := store.Put(ctx, 7, "key-1", "secret-1"); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	got, err := store.Resolve(ctx, 7, "key-1")
	if err != nil || got != "secret-1" {
		t.Fatalf("Resolve got=%q err=%v", got, err)
	}
	if _, err := store.Resolve(ctx, 8, "key-1"); err == nil {
		t.Fatal("expected cross-company key resolve to fail")
	}

	// 轮换后旧 keyId 立即失效。
	if err := store.Put(ctx, 7, "key-2", "secret-2"); err != nil {
		t.Fatalf("rotate failed: %v", err)
	}
	if _, err := store.Resolve(ctx, 7, "key-1"); err == nil {
		t.Fatal("expected old key to be inactive")
	}

	reloaded, err := NewAgentKeyStore(path)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	got, err = reloaded.Resolve(ctx, 7, "key-2")
	if err != nil || got != "secret-2" {
		t.Fatalf("reloaded Resolve got=%q err=%v", got, err)
	}
}
