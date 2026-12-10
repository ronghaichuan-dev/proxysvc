package credentialstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"proxy-svc/internal/consts"
)

const (
	// encryptedFileVersion 是本敏感文件的信封格式版本；旧明文文件没有该字段。
	encryptedFileVersion = 1
	// encryptedFileAlgorithm 标识信封内使用的加密算法。
	encryptedFileAlgorithm = "AES-256-GCM"
)

// errFileMasterKeyNotSet 表示本机文件加密主密钥未配置，用于区分“兼容明文模式”与“配置错误”。
var errFileMasterKeyNotSet = errors.New("credentialstore: file master key is not set")

// encryptedFile 是本机敏感文件的加密信封：格式元信息保持明文，业务内容整体加密。
type encryptedFile struct {
	Version   int    `json:"version"`
	Algorithm string `json:"algorithm"`
	Data      string `json:"data"`
}

// fileMasterKey 从环境变量读取本机文件加密主密钥（base64 32 字节）。
// 主密钥不写 yaml；未设置时返回哨兵错误，配置错误时返回具体错误，禁止静默降级。
func fileMasterKey() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv(consts.AppleAgentFileMasterEnv))
	if raw == "" {
		return nil, errFileMasterKeyNotSet
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("credentialstore: invalid file master key encoding: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("credentialstore: file master key must be 32 bytes, got %d", len(key))
	}
	return key, nil
}

// fileEncryptionEnabled 判断本机文件加密是否启用。
// 本次新增：主密钥未配置时返回 false 以兼容旧明文文件；配置错误时返回错误，避免把错误配置当关闭处理。
func fileEncryptionEnabled() (bool, error) {
	_, err := fileMasterKey()
	if err == nil {
		return true, nil
	}
	if errors.Is(err, errFileMasterKeyNotSet) {
		return false, nil
	}
	return false, err
}

// newFileGCM 用主密钥构造 AES-GCM。
func newFileGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// sealFile 把明文 JSON 加密成信封格式，输出可直接落盘的字节。
func sealFile(plain []byte) ([]byte, error) {
	key, err := fileMasterKey()
	if err != nil {
		return nil, err
	}
	gcm, err := newFileGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nonce, nonce, plain, nil)
	envelope := encryptedFile{
		Version:   encryptedFileVersion,
		Algorithm: encryptedFileAlgorithm,
		Data:      base64.StdEncoding.EncodeToString(sealed),
	}
	return json.Marshal(envelope)
}

// decodeFile 读取本机文件内容：加密信封则解密，旧明文文件原样返回。
// 本次新增：支持已有明文文件平滑迁移，wasEncrypted=false 时调用方应在下次写入时加密回写。
func decodeFile(data []byte) (plain []byte, wasEncrypted bool, err error) {
	if len(data) == 0 {
		return nil, false, nil
	}
	var envelope encryptedFile
	if jsonErr := json.Unmarshal(data, &envelope); jsonErr == nil &&
		envelope.Version == encryptedFileVersion && envelope.Data != "" {
		if envelope.Algorithm != encryptedFileAlgorithm {
			return nil, false, fmt.Errorf("credentialstore: unsupported file encryption algorithm %q", envelope.Algorithm)
		}
		key, keyErr := fileMasterKey()
		if keyErr != nil {
			return nil, false, keyErr
		}
		gcm, gcmErr := newFileGCM(key)
		if gcmErr != nil {
			return nil, false, gcmErr
		}
		raw, decErr := base64.StdEncoding.DecodeString(envelope.Data)
		if decErr != nil {
			return nil, false, fmt.Errorf("credentialstore: invalid encrypted data encoding: %w", decErr)
		}
		if len(raw) < gcm.NonceSize() {
			return nil, false, fmt.Errorf("credentialstore: encrypted data is too short")
		}
		plain, err = gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
		if err != nil {
			return nil, false, fmt.Errorf("credentialstore: decrypt file failed: %w", err)
		}
		return plain, true, nil
	}
	return data, false, nil
}
