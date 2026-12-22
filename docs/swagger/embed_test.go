package swagger

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/swaggo/swag"
)

func TestEmbeddedSwaggerSpec(t *testing.T) {
	raw := SwaggerJSON()
	require.NotEmpty(t, raw)
	require.True(t, json.Valid(raw))

	doc, err := swag.ReadDoc("swagger")
	require.NoError(t, err)
	assert.Equal(t, string(raw), doc)

	raw[0] = 'X'
	assert.NotEqual(t, byte('X'), SwaggerJSON()[0])
}
