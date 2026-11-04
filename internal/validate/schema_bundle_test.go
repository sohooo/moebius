package validate

import (
	"encoding/json"
	"testing"

	"github.com/xeipuuv/gojsonschema"
)

// A schema that fails to compile would silently lose validation coverage at runtime.
func TestEmbeddedSchemaBundleCompiles(t *testing.T) {
	data, err := schemaFS.ReadFile("schemas/index.json")
	if err != nil {
		t.Fatal(err)
	}
	var index schemaIndex
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Schemas) == 0 {
		t.Fatal("embedded schema index is empty")
	}
	for gvk, path := range index.Schemas {
		t.Run(gvk, func(t *testing.T) {
			data, err := schemaFS.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := gojsonschema.NewSchema(gojsonschema.NewBytesLoader(data)); err != nil {
				t.Fatalf("compile %s: %v", path, err)
			}
		})
	}
}
