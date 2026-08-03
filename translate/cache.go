package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const maxCacheEntryBytes int64 = 16 << 20

var cacheKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CacheKeyInput contains every value with translation semantics.
type CacheKeyInput struct {
	Source         string `json:"source"`
	TargetLanguage string `json:"target_language"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	PromptVersion  string `json:"prompt_version"`
	GlossaryDigest string `json:"glossary_digest"`
}

// CacheKey returns a stable SHA-256 of the complete semantic input.
func CacheKey(input CacheKeyInput) string {
	canonical, _ := json.Marshal(input)
	return fmt.Sprintf("%x", sha256.Sum256(canonical))
}

// Cache stores content-addressed translations beneath one private root.
type Cache struct {
	root string
	mu   sync.Mutex
}

// NewCache creates a cache handle without touching the filesystem.
func NewCache(root string) *Cache {
	return &Cache{root: filepath.Clean(root)}
}

type cacheEntry struct {
	SchemaVersion int    `json:"schema_version"`
	Key           string `json:"key"`
	Translation   string `json:"translation"`
}

// Get returns a validated cache entry or a clean miss.
func (cache *Cache) Get(key string) (string, bool, error) {
	if cache == nil {
		return "", false, fmt.Errorf("translation cache is unavailable")
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.getUnlocked(key)
}

func (cache *Cache) getUnlocked(key string) (string, bool, error) {
	if !cacheKeyPattern.MatchString(key) {
		return "", false, fmt.Errorf("translation cache key is invalid")
	}
	path := cache.entryPath(key)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("translation cache entry is unsafe")
	}
	if info.Size() > maxCacheEntryBytes {
		return "", false, fmt.Errorf("translation cache entry exceeds the size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false, fmt.Errorf("translation cache entry could not be read")
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(io.LimitReader(file, maxCacheEntryBytes+1))
	decoder.DisallowUnknownFields()
	var entry cacheEntry
	if err := decoder.Decode(&entry); err != nil {
		return "", false, fmt.Errorf("translation cache entry is corrupt")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return "", false, fmt.Errorf("translation cache entry is corrupt")
	}
	if entry.SchemaVersion != 1 || entry.Key != key || strings.TrimSpace(entry.Translation) == "" {
		return "", false, fmt.Errorf("translation cache entry is corrupt")
	}
	return entry.Translation, true, nil
}

// Put atomically stores one non-empty translation. Existing values are stable.
func (cache *Cache) Put(key, translation string) error {
	stored, err := cache.PutIfAbsent(key, translation)
	if err != nil {
		return err
	}
	if stored != translation {
		return fmt.Errorf("translation cache key has a conflicting value")
	}
	return nil
}

// PutIfAbsent atomically stores a translation and returns the stable value for
// the key. If another worker stored a value first, that existing value wins.
func (cache *Cache) PutIfAbsent(key, translation string) (string, error) {
	if cache == nil {
		return "", fmt.Errorf("translation cache is unavailable")
	}
	if !cacheKeyPattern.MatchString(key) {
		return "", fmt.Errorf("translation cache key is invalid")
	}
	if strings.TrimSpace(translation) == "" {
		return "", fmt.Errorf("translation cache value is empty")
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if existing, ok, err := cache.getUnlocked(key); err != nil {
		return "", err
	} else if ok {
		return existing, nil
	}

	shard := filepath.Join(cache.root, key[:2])
	if err := ensureCacheDirectory(cache.root); err != nil {
		return "", err
	}
	if err := ensureCacheDirectory(shard); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(cacheEntry{SchemaVersion: 1, Key: key, Translation: translation})
	if err != nil {
		return "", fmt.Errorf("translation cache entry could not be encoded")
	}
	encoded = append(encoded, '\n')
	temporary, err := os.CreateTemp(shard, ".cache-*.tmp")
	if err != nil {
		return "", fmt.Errorf("translation cache entry could not be staged")
	}
	tempPath := temporary.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("translation cache entry could not be staged")
	}
	if _, err := io.Copy(temporary, bytes.NewReader(encoded)); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("translation cache entry could not be staged")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("translation cache entry could not be staged")
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("translation cache entry could not be staged")
	}
	if err := os.Rename(tempPath, cache.entryPath(key)); err != nil {
		return "", fmt.Errorf("translation cache entry could not be committed")
	}
	return translation, nil
}

func (cache *Cache) entryPath(key string) string {
	return filepath.Join(cache.root, key[:2], key+".json")
}

func ensureCacheDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("translation cache directory could not be created")
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("translation cache directory is unsafe")
	}
	return nil
}
