// Package siteflow holds validated, non-secret site profile data for a future
// site-level workflow. It deliberately does not start cloning or translation.
package siteflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tamnd/kage/clone"
	"github.com/tamnd/kage/translate"
	"golang.org/x/net/html"
)

const (
	profileSchemaVersion = 1
	maxProfileBytes      = int64(1 << 20)
)

// Profile is non-secret, validated information reused only for a matching site.
type Profile struct {
	SchemaVersion        int                   `json:"schema_version"`
	Host                 string                `json:"host"`
	ScopePrefix          string                `json:"scope_prefix"`
	PreferredPageMode    clone.PageMode        `json:"preferred_page_mode"`
	ContentRule          translate.ContentRule `json:"content_rule"`
	StructureFingerprint string                `json:"structure_fingerprint"`
}

// LoadProfile reads a bounded strict profile. A missing profile is a clean miss.
func LoadProfile(path string) (Profile, bool, error) {
	if err := profilePathSafe(path); err != nil {
		return Profile{}, false, err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return Profile{}, false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return Profile{}, false, fmt.Errorf("site profile is unsafe")
	}
	if info.Size() > maxProfileBytes {
		return Profile{}, false, fmt.Errorf("site profile exceeds the size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return Profile{}, false, fmt.Errorf("site profile could not be read")
	}
	defer file.Close()
	var profile Profile
	decoder := json.NewDecoder(io.LimitReader(file, maxProfileBytes+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		return Profile{}, false, fmt.Errorf("site profile is corrupt")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return Profile{}, false, fmt.Errorf("site profile is corrupt")
	}
	if err := validateProfile(profile); err != nil {
		return Profile{}, false, nil
	}
	return profile, true, nil
}

// SaveProfile atomically writes a validated mode-0600 profile.
func SaveProfile(path string, profile Profile) error {
	if err := profilePathSafe(path); err != nil {
		return err
	}
	if err := validateProfile(profile); err != nil {
		return err
	}
	data, err := json.Marshal(profile)
	if err != nil || int64(len(data)) > maxProfileBytes {
		return fmt.Errorf("site profile is invalid")
	}
	dir := filepath.Dir(path)
	temporary, err := os.CreateTemp(dir, ".site-profile-*.tmp")
	if err != nil {
		return fmt.Errorf("site profile could not be staged")
	}
	tempPath := temporary.Name()
	defer os.Remove(tempPath)
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("site profile could not be staged")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("site profile could not be staged")
	}
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return fmt.Errorf("site profile could not be staged")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("site profile could not be staged")
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("site profile could not be committed")
	}
	return nil
}

// StructureFingerprint hashes element structure and roles, excluding page text.
func StructureFingerprint(doc *html.Node) string {
	if doc == nil {
		return ""
	}
	hash := sha256.New()
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			_, _ = io.WriteString(hash, "<"+strings.ToLower(node.Data)+" role="+strings.ToLower(strings.TrimSpace(attribute(node, "role")))+">")
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if node.Type == html.ElementNode {
			_, _ = io.WriteString(hash, "</"+strings.ToLower(node.Data)+">")
		}
	}
	walk(doc)
	return hex.EncodeToString(hash.Sum(nil))
}

// ProfileCurrent accepts only a profile for exactly the sampled host and layout.
func ProfileCurrent(profile Profile, host string, doc *html.Node) bool {
	return validateProfile(profile) == nil && strings.EqualFold(strings.TrimSpace(profile.Host), strings.TrimSpace(host)) && profile.StructureFingerprint == StructureFingerprint(doc)
}

// BuildProfile records a content rule only if it wins a strict majority.
func BuildProfile(host, scope string, mode clone.PageMode, doc *html.Node, decisions []translate.ScopeDecision) Profile {
	profile := Profile{SchemaVersion: profileSchemaVersion, Host: strings.TrimSpace(host), ScopePrefix: scope, PreferredPageMode: mode, StructureFingerprint: StructureFingerprint(doc)}
	counts := make(map[string]int)
	for _, decision := range decisions {
		if decision.Strategy == "semantic" && stableRule(decision.Rule) {
			counts[decision.Rule.Kind]++
		}
	}
	for kind, count := range counts {
		if count*2 > len(decisions) {
			profile.ContentRule = translate.ContentRule{Kind: kind}
			break
		}
	}
	return profile
}

func stableRule(rule translate.ContentRule) bool {
	if rule.Value != "" {
		return false
	}
	switch rule.Kind {
	case "main", "article", "role-main", "body":
		return true
	default:
		return false
	}
}

func validateProfile(profile Profile) error {
	if profile.SchemaVersion != profileSchemaVersion || strings.TrimSpace(profile.Host) == "" || strings.ContainsAny(profile.Host, "/\\\x00 \t\r\n") ||
		!strings.HasPrefix(profile.ScopePrefix, "/") || strings.ContainsRune(profile.ScopePrefix, 0) ||
		(profile.PreferredPageMode != clone.PageModeAuto && profile.PreferredPageMode != clone.PageModeBrowser) ||
		!stableRule(profile.ContentRule) && profile.ContentRule.Kind != "" ||
		len(profile.StructureFingerprint) != sha256.Size*2 {
		return fmt.Errorf("site profile is invalid")
	}
	if _, err := hex.DecodeString(profile.StructureFingerprint); err != nil {
		return fmt.Errorf("site profile is invalid")
	}
	return nil
}

func profilePathSafe(path string) error {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("site profile path is invalid")
	}
	path = filepath.Clean(path)
	if info, err := os.Lstat(path); err == nil && (info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return fmt.Errorf("site profile path is unsafe")
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("site profile path is unsafe")
	}
	parent := filepath.Dir(path)
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("site profile parent is unsafe")
	}
	return nil
}

func attribute(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if strings.EqualFold(attr.Key, key) {
			return attr.Val
		}
	}
	return ""
}
