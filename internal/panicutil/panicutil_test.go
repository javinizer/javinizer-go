package panicutil

import (
	"errors"
	"strings"
	"testing"
)

func TestRecoverFormatters(t *testing.T) {
	for _, fn := range []func(any) error{FormatRecover, FormatRecoverWithStack, HandleRecover, HandleRecoverWithStack} {
		if err := fn(nil); err != nil {
			t.Errorf("expected nil error, got %v", err)
		}
	}
	for _, tc := range []struct {
		fn        func(any) error
		in        any
		want      string
		wantStack bool
	}{
		{FormatRecover, "something broke", "panic: something broke", false},
		{FormatRecover, errors.New("base error"), "panic: base error", false},
		{FormatRecover, 42, "panic: 42", false},
		{FormatRecoverWithStack, "boom", "panic: boom", true},
		{HandleRecover, "test panic", "panic: test panic", false},
		{HandleRecoverWithStack, "boom", "panic: boom", false},
	} {
		err := tc.fn(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "goroutine") != tc.wantStack {
			t.Errorf("got %v, want %q (stack=%v)", err, tc.want, tc.wantStack)
		}
	}
}
