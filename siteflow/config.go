package siteflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/tamnd/kage/clone"
)

// Overrides records only values explicitly supplied by a caller.
type Overrides struct {
	ScopePrefixSet  bool
	ScopePrefix     string
	MaxPagesSet     bool
	MaxPages        int
	SelectorSet     bool
	Selector        string
	WorkersSet      bool
	Workers         int
	BatchSizeSet    bool
	BatchSize       int
	BrowserPagesSet bool
	BrowserPages    int
	CrawlDelaySet   bool
	CrawlDelay      time.Duration
}

// captureFingerprint is stable across processes and records every clone
// setting that can alter the private capture. Values are persisted only as a
// digest, so public workflow state never needs to expose configuration detail.
func captureFingerprint(cfg clone.Config, overrideValues ...Overrides) string {
	overrides := Overrides{}
	if len(overrideValues) != 0 {
		overrides = overrideValues[0]
	}
	extensions := make([]string, 0, len(cfg.SkipAssetExts))
	for extension, enabled := range cfg.SkipAssetExts {
		if enabled {
			extensions = append(extensions, extension)
		}
	}
	sort.Strings(extensions)
	type fingerprintConfig struct {
		ScopePrefix, Traversal, PageMode, UserAgent, ChromeBin, ControlURL, Reserved, CaptureIdentity string
		MaxPages, MaxDepth, Workers, AssetWorkers, BrowserPages                                       int
		MaxAssetBytes                                                                                 int64
		Timeout, Settle, RenderTimeout, CrawlDelay                                                    time.Duration
		AssetSameDomain, IncludeSubdomains, RespectRobots, FollowSitemap                              bool
		Headless, KeepNoscript, MobileReadable, Scroll, Resume, Refresh                               bool
		Force, Persist                                                                                bool
		ExcludePaths, SkipAssetExts                                                                   []string
		Overrides                                                                                     Overrides
	}
	data, _ := json.Marshal(fingerprintConfig{
		ScopePrefix: cfg.ScopePrefix, Traversal: cfg.Traversal, PageMode: string(cfg.PageMode), UserAgent: cfg.UserAgent, ChromeBin: cfg.ChromeBin, ControlURL: cfg.ControlURL, Reserved: cfg.Reserved, CaptureIdentity: cfg.CaptureIdentity,
		MaxPages: cfg.MaxPages, MaxDepth: cfg.MaxDepth, Workers: cfg.Workers, AssetWorkers: cfg.AssetWorkers, BrowserPages: cfg.BrowserPages, MaxAssetBytes: cfg.MaxAssetBytes,
		Timeout: cfg.Timeout, Settle: cfg.Settle, RenderTimeout: cfg.RenderTimeout, CrawlDelay: cfg.CrawlDelay,
		AssetSameDomain: cfg.AssetSameDomain, IncludeSubdomains: cfg.IncludeSubdomains, RespectRobots: cfg.RespectRobots, FollowSitemap: cfg.FollowSitemap,
		Headless: cfg.Headless, KeepNoscript: cfg.KeepNoscript, MobileReadable: cfg.MobileReadable, Scroll: cfg.Scroll, Resume: cfg.Resume, Refresh: cfg.Refresh, Force: cfg.Force, Persist: cfg.Persist,
		ExcludePaths: append([]string(nil), cfg.ExcludePaths...), SkipAssetExts: extensions, Overrides: overrides,
	})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Config configures an entire private-capture then public-publish workflow.
type Config struct {
	URL, OutDir, TargetLanguage, Model, GlossaryPath string
	RetryFailed                                      bool
	Overrides                                        Overrides
	HTTPClient                                       *http.Client
	Renderer                                         clone.PageRenderer
	RendererFactory                                  clone.RendererFactory
	// CaptureIdentity is a non-secret stable identity for custom HTTP or
	// rendering dependencies. Without it, completion reuse is disabled.
	CaptureIdentity string
	RunID           string
}

// DefaultConfig supplies the non-secret defaults shared by the site workflow.
func DefaultConfig(rawURL, outDir string) Config {
	return Config{
		URL:            rawURL,
		OutDir:         outDir,
		TargetLanguage: "zh-CN",
		Model:          "deepseek-chat",
	}
}
