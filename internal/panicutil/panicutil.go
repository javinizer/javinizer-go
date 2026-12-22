// Package panicutil provides shared panic recovery utilities.
package panicutil

import (
	"fmt"
	"runtime/debug"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// FormatRecover converts a recovered panic value into a formatted error.
func FormatRecover(recovered interface{}) error {
	if recovered == nil {
		return nil
	}
	return fmt.Errorf("panic: %v", recovered)
}

// HandleRecover converts a recovered panic value into a formatted error and logs it at error level.
func HandleRecover(recovered interface{}) error {
	if recovered == nil {
		return nil
	}
	err := FormatRecover(recovered)
	logging.Errorf("%v", err)
	return err
}

// HandleRecoverWithStack is like HandleRecover but logs the goroutine stack trace for debugging.
func HandleRecoverWithStack(recovered interface{}) error {
	if recovered == nil {
		return nil
	}
	logging.Errorf("%v", FormatRecoverWithStack(recovered))
	return FormatRecover(recovered)
}

// FormatRecoverWithStack is like FormatRecover but includes the goroutine stack trace in the error message.
func FormatRecoverWithStack(recovered interface{}) error {
	if recovered == nil {
		return nil
	}
	return fmt.Errorf("panic: %v\n%s", recovered, debug.Stack())
}
