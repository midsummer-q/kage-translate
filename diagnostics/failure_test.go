package diagnostics

import (
	"errors"
	"fmt"
	"testing"
)

type repeatedError struct{ err error }

func (e repeatedError) Error() string { return e.err.Error() }
func (e repeatedError) Unwrap() error { return e.err }

func TestCauseChainUnwrapsWithoutDuplicatesAndIsBounded(t *testing.T) {
	var err error = errors.New("root")
	for i := 0; i < 20; i++ {
		err = fmt.Errorf("layer-%d: %w", i, err)
	}
	err = repeatedError{err: err}

	got := CauseChain(err)
	if len(got) != 16 {
		t.Fatalf("CauseChain length = %d, want 16: %#v", len(got), got)
	}
	seen := make(map[string]bool, len(got))
	for _, text := range got {
		if seen[text] {
			t.Fatalf("CauseChain duplicated %q: %#v", text, got)
		}
		seen[text] = true
	}
}
