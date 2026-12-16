package loghub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TokenStore 把刷新后的 token 落到插件数据目录。
// OpsHub 的 refresh_token 会轮换：每次刷新作废旧值，而 DBX 只会重新下发连接里
// 保存的原始凭证，sidecar 重启后若不落盘就会拿着已作废的 refresh_token 反复 401。
type TokenStore struct {
	path string
	mu   sync.Mutex
}

type tokenFile struct {
	Tokens map[string]tokenEntry `json:"tokens"`
}

type tokenEntry struct {
	AccessToken   string    `json:"accessToken"`
	RefreshToken  string    `json:"refreshToken"`
	ConfigAccess  string    `json:"configAccess"`
	ConfigRefresh string    `json:"configRefresh"`
	SavedAt       time.Time `json:"savedAt"`
}

// NewFileTokenStore 返回以 path 为存储文件的 token 仓库。
func NewFileTokenStore(path string) *TokenStore {
	return &TokenStore{path: path}
}

// Load 返回与当前连接配置匹配的已刷新 token。
// configAccess / configRefresh 是 DBX 下发的原始凭证：只有它们与保存时一致，
// 才说明用户没有重贴 token，保存的轮换值仍然有效；不一致时视为用户换了凭证，丢弃旧条目。
func (s *TokenStore) Load(key, configAccess, configRefresh string) (access, refresh string) {
	if s == nil || strings.TrimSpace(key) == "" {
		return "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, ok := s.readLocked()
	if !ok {
		return "", ""
	}
	entry, ok := file.Tokens[storeKey(key)]
	if !ok {
		return "", ""
	}
	if entry.ConfigAccess != configAccess || entry.ConfigRefresh != configRefresh {
		s.deleteLocked(file, key)
		return "", ""
	}
	return entry.AccessToken, entry.RefreshToken
}

// Save 覆盖保存某个连接刷新后的 token，并记录当时的连接配置凭证。
func (s *TokenStore) Save(key, access, refresh, configAccess, configRefresh string) {
	if s == nil || strings.TrimSpace(key) == "" || access == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, ok := s.readLocked()
	if !ok || file.Tokens == nil {
		file = tokenFile{Tokens: map[string]tokenEntry{}}
	}
	file.Tokens[storeKey(key)] = tokenEntry{
		AccessToken:   access,
		RefreshToken:  refresh,
		ConfigAccess:  configAccess,
		ConfigRefresh: configRefresh,
		SavedAt:       time.Now().UTC(),
	}
	s.writeLocked(file)
}

// Delete 丢弃某个连接的持久化 token。
func (s *TokenStore) Delete(key string) {
	if s == nil || strings.TrimSpace(key) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, ok := s.readLocked()
	if !ok {
		return
	}
	s.deleteLocked(file, key)
}

func (s *TokenStore) deleteLocked(file tokenFile, key string) {
	hashed := storeKey(key)
	if _, exists := file.Tokens[hashed]; !exists {
		return
	}
	delete(file.Tokens, hashed)
	if len(file.Tokens) == 0 {
		_ = os.Remove(s.path)
		return
	}
	s.writeLocked(file)
}

// storeKey 用连接标识做键并散列，避免文件名或日志里出现原始连接 ID。
func storeKey(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return hex.EncodeToString(sum[:])
}

func (s *TokenStore) readLocked() (tokenFile, bool) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return tokenFile{}, false
	}
	var file tokenFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Tokens == nil {
		// 文件损坏按空处理：宁可重新刷新，也不要让坏数据卡住认证。
		return tokenFile{}, false
	}
	return file, true
}

func (s *TokenStore) writeLocked(file tokenFile) {
	payload, err := json.Marshal(file)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
	}
}
