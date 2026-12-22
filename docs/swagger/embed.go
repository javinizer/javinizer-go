package swagger

import (
	_ "embed"
	"encoding/json"

	"github.com/swaggo/swag"
)

//go:embed swagger.json
var swaggerJSON []byte

type embeddedSpec struct{}

func (embeddedSpec) ReadDoc() string { return string(swaggerJSON) }

func init() {
	if !json.Valid(swaggerJSON) {
		panic("swagger: embedded swagger.json is not valid JSON")
	}
	swag.Register("swagger", embeddedSpec{})
}

// SwaggerJSON returns a copy of the embedded OpenAPI specification.
func SwaggerJSON() []byte {
	cp := make([]byte, len(swaggerJSON))
	copy(cp, swaggerJSON)
	return cp
}
