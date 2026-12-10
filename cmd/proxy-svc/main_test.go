package main

import "testing"

// TestValidateKeyIdCompany 覆盖 put-key 写入前的 keyId 公司校验：
// 同公司放行，跨公司/空值/格式异常/非法公司 ID 均拒绝。
func TestValidateKeyIdCompany(t *testing.T) {
	tests := []struct {
		name      string
		keyId     string
		companyId int
		wantErr   bool
	}{
		{name: "same company", keyId: "apple-agent-5-7be27846a2532a5b", companyId: 5, wantErr: false},
		{name: "trim spaces", keyId: "  apple-agent-5-7be27846a2532a5b  ", companyId: 5, wantErr: false},
		{name: "other company", keyId: "apple-agent-5-7be27846a2532a5b", companyId: 1, wantErr: true},
		{name: "empty key id", keyId: "", companyId: 1, wantErr: true},
		{name: "missing prefix", keyId: "agent-5-7be27846a2532a5b", companyId: 5, wantErr: true},
		{name: "missing suffix", keyId: "apple-agent-5", companyId: 5, wantErr: true},
		{name: "invalid company id", keyId: "apple-agent-x-7be27846a2532a5b", companyId: 5, wantErr: true},
		{name: "zero company id", keyId: "apple-agent-0-7be27846a2532a5b", companyId: 5, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateKeyIdCompany(tt.keyId, tt.companyId)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateKeyIdCompany(%q, %d) error = %v, wantErr = %t", tt.keyId, tt.companyId, err, tt.wantErr)
			}
		})
	}
}
