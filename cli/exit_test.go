package cli

import (
	"context"
	"errors"
	"testing"
)

func TestExitErrorWrapsAndReportsCode(t *testing.T) {
	cause := errors.New("safe failure")
	err := &ExitError{Code: 2, Err: cause}
	if err.Error() != cause.Error() || !errors.Is(err, cause) || err.ExitCode() != 2 {
		t.Fatalf("unexpected exit error behavior: %v", err)
	}
}

func TestExitCodeMapping(t *testing.T) {
	if got := exitCode(nil); got != 0 {
		t.Fatalf("nil exit code = %d", got)
	}
	if got := exitCode(&ExitError{Code: 2, Err: errors.New("partial")}); got != 2 {
		t.Fatalf("typed exit code = %d", got)
	}
	if got := exitCode(context.Canceled); got != 130 {
		t.Fatalf("cancel exit code = %d", got)
	}
	if got := exitCode(errors.New("fatal")); got != 1 {
		t.Fatalf("fatal exit code = %d", got)
	}
}
