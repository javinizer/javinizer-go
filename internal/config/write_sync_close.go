package config

import (
	"fmt"
	"io"
)

type syncWriteCloser interface {
	io.Writer
	io.Closer
	Sync() error
}

func writeSyncClose(file syncWriteCloser, data []byte, description string) error {
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("failed to write %s: %w", description, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("failed to sync %s: %w", description, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close %s: %w", description, err)
	}
	return nil
}
