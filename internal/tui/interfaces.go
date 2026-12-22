package tui

import "context"

type backgroundRunner interface {
	Go(fn func() error) error
	Wait() error
	Stop()
	Context() context.Context
}
