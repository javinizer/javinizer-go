package coverage

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadMergedBlocks_ScannerErrors(t *testing.T) {
	sentinel := errors.New("boom")

	if _, err := readMergedBlocks(iotest.ErrReader(sentinel)); err == nil || !errors.Is(err, sentinel) {
		t.Fatalf("expected header read error wrapping sentinel, got %v", err)
	}

	afterHeader := io.MultiReader(strings.NewReader("mode: atomic\n"), iotest.ErrReader(sentinel))
	if _, err := readMergedBlocks(afterHeader); err == nil || !errors.Is(err, sentinel) {
		t.Fatalf("expected body read error wrapping sentinel, got %v", err)
	}
}
