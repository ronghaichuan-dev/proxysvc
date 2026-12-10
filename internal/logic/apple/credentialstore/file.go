// Package credentialstore 提供 proxy-svc 在本机存储 Apple 凭证的实现。
// 凭证永不进中心数据库或中心日志; 只有物理服务器上的 proxy-svc 进程能读写此存储。
//
// 当前实现: 单个 JSON 文件 + 0600 权限；配置本机主密钥后使用 AES-256-GCM 信封加密落盘。
// 未配置主密钥时兼容旧明文文件并打印告警；主密钥配置错误时拒绝启动，避免静默降级。
package credentialstore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
	"proxy-svc/internal/util/logger"
)

// FileStore 实现 contract.CredentialStore, 凭证保存在本机一个受限权限的文件里。
// 本次调整：配置本机主密钥后凭证内容加密落盘，避免私钥明文文件泄露。
type FileStore struct {
	mu      sync.RWMutex
	path    string
	records map[string]*storedCredential
	encrypt bool // 是否启用文件加密落盘；由本机主密钥配置决定
}

type storedCredential struct {
	AccountInfo string               `json:"account_info"`
	Ref         *appleapi.AccountRef `json:"ref"`
	UpdatedAt   time.Time            `json:"updated_at"`
}

// NewFileStore 打开(或创建)本机凭证存储文件。
// 本次调整：读取本机文件加密开关；主密钥配置错误直接返回错误，未配置时告警并保持旧明文兼容。
func NewFileStore(path string) (*FileStore, error) {
	if path == "" {
		return nil, fmt.Errorf("credentialstore: path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	encrypt, err := fileEncryptionEnabled()
	if err != nil {
		return nil, err
	}
	if !encrypt {
		logger.Warnf("[AppleAgent] %s 未设置，凭证文件将以明文落盘，生产环境务必配置", consts.AppleAgentFileMasterEnv)
	}
	store := &FileStore{path: path, records: make(map[string]*storedCredential), encrypt: encrypt}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

// load 读取本机凭证文件。
// 本次调整：支持加密信封与旧明文两种格式；旧明文文件在加密开启时立即回写为密文。
func (s *FileStore) load() error {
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
	if err := json.Unmarshal(plain, &s.records); err != nil {
		return err
	}
	if !wasEncrypted && s.encrypt {
		return s.flush()
	}
	return nil
}

// flush 把内存状态写回本机文件, 权限 0600；启用加密时写入 AES-GCM 信封。
// 本次调整：落盘前按开关加密，避免私钥明文出现在磁盘上。
func (s *FileStore) flush() error {
	data, err := json.MarshalIndent(s.records, "", "  ")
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

func (s *FileStore) Put(_ context.Context, companyId int, ref *appleapi.AccountRef, accountInfo string) error {
	key := contract.LocalKey(ref, companyId)
	if key == "" {
		return fmt.Errorf("credentialstore: invalid account ref")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[key] = &storedCredential{
		AccountInfo: accountInfo,
		Ref:         ref,
		UpdatedAt:   time.Now(),
	}
	return s.flush()
}

func (s *FileStore) Get(_ context.Context, companyId int, ref *appleapi.AccountRef) (string, error) {
	key := contract.LocalKey(ref, companyId)
	s.mu.RLock()
	rec, ok := s.records[key]
	s.mu.RUnlock()
	if !ok || rec == nil {
		return "", fmt.Errorf("credentialstore: credential not configured for %s", key)
	}
	return rec.AccountInfo, nil
}

func (s *FileStore) Delete(_ context.Context, companyId int, ref *appleapi.AccountRef) error {
	key := contract.LocalKey(ref, companyId)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, key)
	return s.flush()
}

func (s *FileStore) List(_ context.Context, companyId int) ([]*appleapi.CredentialSummary, error) {
	prefix := fmt.Sprintf("%d|", companyId)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*appleapi.CredentialSummary, 0)
	for key, rec := range s.records {
		if len(key) < len(prefix) || key[:len(prefix)] != prefix {
			continue
		}
		out = append(out, &appleapi.CredentialSummary{
			Ref:        rec.Ref,
			Configured: true,
			UpdatedAt:  rec.UpdatedAt.Format(time.RFC3339),
		})
	}
	return out, nil
}
