package scraperutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRegistrationCatalogGetOptionsUnknown(t *testing.T) {
	t.Parallel()
	cat := newregistrationCatalog()
	_, ok := cat.GetOptions("does-not-exist")
	assert.False(t, ok)
}
