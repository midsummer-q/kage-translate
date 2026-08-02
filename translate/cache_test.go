package translate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
)

func TestCacheKeyIncludesEverySemanticField(t *testing.T) {
	base := CacheKeyInput{
		Source:         "Install GDB",
		TargetLanguage: "zh-CN",
		Provider:       "deepseek",
		Model:          "deepseek-chat",
		PromptVersion:  "kage-translate-v1",
		GlossaryDigest: "glossary-a",
	}
	baseKey := CacheKey(base)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(baseKey) {
		t.Fatalf("key = %q, want lowercase SHA-256", baseKey)
	}
	tests := []CacheKeyInput{
		{Source: "Changed", TargetLanguage: base.TargetLanguage, Provider: base.Provider, Model: base.Model, PromptVersion: base.PromptVersion, GlossaryDigest: base.GlossaryDigest},
		{Source: base.Source, TargetLanguage: "ja-JP", Provider: base.Provider, Model: base.Model, PromptVersion: base.PromptVersion, GlossaryDigest: base.GlossaryDigest},
		{Source: base.Source, TargetLanguage: base.TargetLanguage, Provider: "other", Model: base.Model, PromptVersion: base.PromptVersion, GlossaryDigest: base.GlossaryDigest},
		{Source: base.Source, TargetLanguage: base.TargetLanguage, Provider: base.Provider, Model: "other-model", PromptVersion: base.PromptVersion, GlossaryDigest: base.GlossaryDigest},
		{Source: base.Source, TargetLanguage: base.TargetLanguage, Provider: base.Provider, Model: base.Model, PromptVersion: "v2", GlossaryDigest: base.GlossaryDigest},
		{Source: base.Source, TargetLanguage: base.TargetLanguage, Provider: base.Provider, Model: base.Model, PromptVersion: base.PromptVersion, GlossaryDigest: "glossary-b"},
	}
	for index, changed := range tests {
		if got := CacheKey(changed); got == baseKey {
			t.Fatalf("changed field case %d reused key %q", index, got)
		}
	}
}

func TestCacheRoundTripAndMissingEntry(t *testing.T) {
	cache := NewCache(filepath.Join(t.TempDir(), "cache"))
	key := CacheKey(CacheKeyInput{Source: "source", TargetLanguage: "zh-CN", Provider: "deepseek", Model: "deepseek-chat", PromptVersion: "v1", GlossaryDigest: "g"})
	if value, ok, err := cache.Get(key); err != nil || ok || value != "" {
		t.Fatalf("missing Get() = %q, %v, %v", value, ok, err)
	}
	if err := cache.Put(key, "中文译文"); err != nil {
		t.Fatal(err)
	}
	value, ok, err := cache.Get(key)
	if err != nil || !ok || value != "中文译文" {
		t.Fatalf("Get() = %q, %v, %v", value, ok, err)
	}
}

func TestCacheRejectsInvalidOrCorruptEntries(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	cache := NewCache(root)
	key := CacheKey(CacheKeyInput{Source: "source", TargetLanguage: "zh-CN", Provider: "deepseek", Model: "deepseek-chat", PromptVersion: "v1", GlossaryDigest: "g"})
	if err := cache.Put("not-a-key", "translation"); err == nil {
		t.Fatal("Put() accepted invalid key")
	}
	if err := cache.Put(key, ""); err == nil {
		t.Fatal("Put() accepted empty translation")
	}
	path := filepath.Join(root, key[:2], key+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"key":"wrong","translation":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cache.Get(key); err == nil {
		t.Fatal("Get() accepted corrupt key binding")
	}
}

func TestCacheConcurrentSameValueWritesProduceOneValidEntry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	cache := NewCache(root)
	key := CacheKey(CacheKeyInput{Source: "shared", TargetLanguage: "zh-CN", Provider: "deepseek", Model: "deepseek-chat", PromptVersion: "v1", GlossaryDigest: "g"})
	var wg sync.WaitGroup
	errors := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errors <- cache.Put(key, "共享译文")
		}()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatalf("concurrent Put() error = %v", err)
		}
	}
	value, ok, err := cache.Get(key)
	if err != nil || !ok || value != "共享译文" {
		t.Fatalf("Get() = %q, %v, %v", value, ok, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, key[:2]))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != key+".json" {
		t.Fatalf("cache entries = %v, want one final entry", entries)
	}
	data, err := os.ReadFile(filepath.Join(root, key[:2], key+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("cache entry is invalid JSON: %v", err)
	}
}
