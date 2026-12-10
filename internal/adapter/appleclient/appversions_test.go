package appleclient

import (
	"context"
	"strings"
	"testing"
)

func TestListAppStoreVersionsValidatesInput(t *testing.T) {
	c := &Client{}
	if _, err := c.ListAppStoreVersions(context.Background(), "{}", " "); err == nil || !strings.Contains(err.Error(), "应用不能为空") {
		t.Fatalf("empty appId error = %v", err)
	}
	if _, err := c.ListAppStoreVersions(context.Background(), "not-json", "app"); err == nil || !strings.Contains(err.Error(), "解析Apple开发者账号配置失败") {
		t.Fatalf("invalid credential error = %v", err)
	}
}
