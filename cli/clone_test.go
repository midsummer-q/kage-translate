package cli

import (
	"testing"

	"github.com/tamnd/kage/clone"
)

func TestCloneConfigRetainsBrowserModeAfterFlagOverlays(t *testing.T) {
	f := &cloneFlags{out: t.TempDir(), workers: 2, noRobots: true, noResume: true}
	cfg := cloneConfig(f)
	if cfg.PageMode != clone.PageModeBrowser {
		t.Fatalf("clone config mode = %q, want %q", cfg.PageMode, clone.PageModeBrowser)
	}
}
