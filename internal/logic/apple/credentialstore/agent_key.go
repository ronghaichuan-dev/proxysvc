package credentialstore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
	"proxy-svc/internal/util/logger"
)

// AgentKeyStore 是 proxy-svc 本机的 HMAC 密钥文件存储。
// keyId/secret 不写 yaml：由本机 put-key 命令写入 0600 文件。
// 本次调整：配置本机主密钥后 secret 加密落盘，避免 HMAC 密钥明文泄露。
type AgentKeyStore struct {
	mu      sync.RWMutex
	path    string
	active  map[string]string // companyId -> keyId
	secrets map[string]string // companyId|keyId -> secret
	encrypt bool
}

type agentKeyFile struct {
	Active  map[string]string `json:"active"`
	Secrets map[string]string `json:"secrets"`
}

var _ contract.AgentKeyStore = (*AgentKeyStore)(nil)

// NewAgentKeyStore 打开（或创建）本机鉴权密钥文件。
// 本次调整：主密钥配置错误直接返回错误，未配置时告警并保持旧明文兼容。
func NewAgentKeyStore(path string) (*AgentKeyStore, error) {
	if path == "" {
		return nil, fmt.Errorf("credentialstore: agent key path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	encrypt, err := fileEncryptionEnabled()
	if err != nil {
		return nil, err
	}
	if !encrypt {
		logger.Warnf("[AppleAgent] %s 未设置，HMAC 密钥文件将以明文落盘，生产环境务必配置", consts.AppleAgentFileMasterEnv)
	}
	store := &AgentKeyStore{
		path:    path,
		active:  make(map[string]string),
		secrets: make(map[string]string),
		encrypt: encrypt,
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

// load 读取本机鉴权密钥文件。
// 本次调整：支持加密信封与旧明文两种格式；旧明文文件在加密开启时立即回写为密文。
func (s *AgentKeyStore) load() error {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	plain, wasEncrypted, err := decodeFile(data)
	if err != nil {
		return err
	}
	if len(plain) == 0 {
		return nil
	}
	var file agentKeyFile
	if err := json.Unmarshal(plain, &file); err != nil {
		return err
	}
	if file.Active != nil {
		s.active = file.Active
	}
	if file.Secrets != nil {
		s.secrets = file.Secrets
	}
	if !wasEncrypted && s.encrypt {
		return s.flush()
	}
	return nil
}

// flush 把内存状态写回本机文件, 权限 0600；启用加密时写入 AES-GCM 信封。
// 本次调整：落盘前按开关加密，避免 HMAC secret 明文出现在磁盘上。
func (s *AgentKeyStore) flush() error {
	data, err := json.MarshalIndent(agentKeyFile{Active: s.active, Secrets: s.secrets}, "", "  ")
	if err != nil {
		return err
	}
	if s.encrypt {
		data, err = sealFile(data)
		if err != nil {
			return err
		}
	}
	return os.WriteFile(s.path, data, 0600)
}

func companyKey(companyId int) string {
	return fmt.Sprintf("%d", companyId)
}

func secretKey(companyId int, keyId string) string {
	return fmt.Sprintf("%d|%s", companyId, keyId)
}

// Put 写入并激活新的 keyId/secret。旧密钥保留在文件中但不作为当前生效密钥。
func (s *AgentKeyStore) Put(_ context.Context, companyId int, keyId, secret string) error {
	if companyId <= 0 || keyId == "" || secret == "" {
		return fmt.Errorf("credentialstore: invalid agent key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[companyKey(companyId)] = keyId
	s.secrets[secretKey(companyId, keyId)] = secret
	return s.flush()
}

// Resolve 只返回当前生效且与 keyId 匹配的 secret，防止旧密钥继续被使用。
func (s *AgentKeyStore) Resolve(_ context.Context, companyId int, keyId string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	active, ok := s.active[companyKey(companyId)]
	if !ok || active != keyId {
		return "", fmt.Errorf("credentialstore: key %s is not active for company %d", keyId, companyId)
	}
	secret, ok := s.secrets[secretKey(companyId, keyId)]
	if !ok || secret == "" {
		return "", fmt.Errorf("credentialstore: secret not configured for key %s", keyId)
	}
	return secret, nil
}

// Summary 返回当前生效 keyId 与更新时间（非敏感），用于本地检查。
func (s *AgentKeyStore) Summary(companyId int) (string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keyId := s.active[companyKey(companyId)]
	info, err := os.Stat(s.path)
	if err != nil {
		return keyId, ""
	}
	return keyId, info.ModTime().Format(time.RFC3339)
}
