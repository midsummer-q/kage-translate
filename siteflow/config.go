package siteflow

import (
	"net/http"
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

// Config configures an entire private-capture then public-publish workflow.
type Config struct {
	URL, OutDir, TargetLanguage, Model, GlossaryPath string
	RetryFailed                                      bool
	Overrides                                        Overrides
	HTTPClient                                       *http.Client
	Renderer                                         clone.PageRenderer
	RunID                                            string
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
