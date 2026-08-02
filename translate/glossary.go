package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const maxGlossaryBytes int64 = 1 << 20

// Glossary contains normalized terminology and its cache-invalidating digest.
type Glossary struct {
	Terms  map[string]string
	Digest string
}

// LoadGlossary reads a bounded JSON or YAML string map without exposing content.
func LoadGlossary(path string) (Glossary, error) {
	if strings.TrimSpace(path) == "" {
		return canonicalGlossary(map[string]string{})
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return Glossary{}, fmt.Errorf("translation glossary is not a regular file")
	}
	if info.Size() > maxGlossaryBytes {
		return Glossary{}, fmt.Errorf("translation glossary exceeds the size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return Glossary{}, fmt.Errorf("translation glossary could not be read")
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxGlossaryBytes+1))
	if err != nil || int64(len(data)) > maxGlossaryBytes {
		return Glossary{}, fmt.Errorf("translation glossary could not be read")
	}

	var terms map[string]string
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		terms, err = decodeJSONGlossary(data)
	case ".yaml", ".yml":
		terms, err = decodeYAMLGlossary(data)
	default:
		return Glossary{}, fmt.Errorf("translation glossary must be JSON or YAML")
	}
	if err != nil {
		return Glossary{}, fmt.Errorf("translation glossary is invalid")
	}
	return canonicalGlossary(terms)
}

func decodeJSONGlossary(data []byte) (map[string]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("invalid JSON glossary")
	}
	result := make(map[string]string)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, fmt.Errorf("invalid JSON glossary key")
		}
		if _, exists := result[key]; exists {
			return nil, fmt.Errorf("duplicate JSON glossary key")
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, fmt.Errorf("invalid JSON glossary")
	}
	if token, err = decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON glossary content")
	}
	return result, nil
}

func decodeYAMLGlossary(data []byte) (map[string]string, error) {
	var result map[string]string
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&result); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("multiple YAML glossary documents")
	}
	if result == nil {
		return nil, fmt.Errorf("empty YAML glossary")
	}
	return result, nil
}

func canonicalGlossary(terms map[string]string) (Glossary, error) {
	normalized := make(map[string]string, len(terms))
	for rawKey, rawValue := range terms {
		key := strings.TrimSpace(rawKey)
		value := strings.TrimSpace(rawValue)
		if key == "" || value == "" {
			return Glossary{}, fmt.Errorf("translation glossary terms must not be blank")
		}
		if _, exists := normalized[key]; exists {
			return Glossary{}, fmt.Errorf("translation glossary contained duplicate terms")
		}
		normalized[key] = value
	}
	canonical, err := json.Marshal(normalized)
	if err != nil {
		return Glossary{}, fmt.Errorf("translation glossary could not be normalized")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(canonical))
	return Glossary{Terms: normalized, Digest: digest}, nil
}
