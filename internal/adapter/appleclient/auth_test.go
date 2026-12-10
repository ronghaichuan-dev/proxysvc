package appleclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
)

func TestParsePrivateKeyPEMFormats(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	standard := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))

	tests := []struct {
		name string
		raw  string
	}{
		{"standard newlines", standard},
		{"CRLF newlines", strings.ReplaceAll(standard, "\n", "\r\n")},
		{"literal backslash n", strings.ReplaceAll(standard, "\n", `\n`)},
		{"spaces instead of newlines", collapsePEMToSingleLine(standard)},
		{"quoted literal backslash n", `"` + strings.ReplaceAll(standard, "\n", `\n`) + `"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePrivateKey(tt.raw)
			if err != nil {
				t.Fatalf("parsePrivateKey() error = %v", err)
			}
			if got == nil || got.D.Cmp(key.D) != 0 {
				t.Fatal("parsePrivateKey() returned a different key")
			}
		})
	}
}

func TestParsePrivateKeyRejectsInvalidPEM(t *testing.T) {
	if _, err := parsePrivateKey("not a pem block"); err == nil {
		t.Fatal("parsePrivateKey() should reject invalid PEM")
	}
}

// collapsePEMToSingleLine 模拟弹窗粘贴时换行被压成空格的格式。
func collapsePEMToSingleLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) < 3 {
		return s
	}
	return lines[0] + " " + strings.Join(lines[1:len(lines)-1], " ") + " " + lines[len(lines)-1]
}
