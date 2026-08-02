package cli

import (
	"context"
	"errors"
)

// ExitError lets a command choose a stable process exit code.
type ExitError struct {
	Code int
	Err  error
}

func (err *ExitError) Error() string {
	if err == nil || err.Err == nil {
		return "命令执行失败"
	}
	return err.Err.Error()
}

func (err *ExitError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Err
}

func (err *ExitError) ExitCode() int {
	if err == nil || err.Code <= 0 {
		return 1
	}
	return err.Code
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}
