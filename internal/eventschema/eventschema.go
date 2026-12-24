// Package eventschema checks events against the JSON Schemas of the pinned
// contract (api/events). Only tests use it: what Bahi writes is fixed by its
// Go types, so a check on every posting would cost time and find nothing new.
package eventschema

import (
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	contract "github.com/pixmania2/bahi/api"
)

// baseURL gives the schemas an address. They refer to each other by file
// name, which is resolved against it; nothing is ever fetched.
const baseURL = "https://bahi.invalid/events/"

// compiled builds the schema on first use. sync.OnceValues runs the function
// once and gives every caller the same two results.
var compiled = sync.OnceValues(compile)

func compile() (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	// In JSON Schema 2020-12, "format" is only a comment unless asked for.
	// Without this, any string would pass as a uuid, date or timestamp.
	c.AssertFormat()
	names, err := fs.Glob(contract.Files, "events/*.schema.json")
	if err != nil {
		return nil, fmt.Errorf("eventschema: %w", err)
	}
	for _, name := range names {
		text, err := contract.Files.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("eventschema: %w", err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(text))
		if err != nil {
			return nil, fmt.Errorf("eventschema: %s: %w", name, err)
		}
		if err := c.AddResource(baseURL+path.Base(name), doc); err != nil {
			return nil, fmt.Errorf("eventschema: %s: %w", name, err)
		}
	}
	s, err := c.Compile(baseURL + "envelope.schema.json")
	if err != nil {
		return nil, fmt.Errorf("eventschema: %w", err)
	}
	return s, nil
}

// Validate reports whether event, a complete CloudEvents envelope in JSON,
// fits the contract. The envelope schema picks the schema of data by type.
func Validate(event []byte) error {
	schema, err := compiled()
	if err != nil {
		return err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(event))
	if err != nil {
		return fmt.Errorf("eventschema: event is not JSON: %w", err)
	}
	return schema.Validate(doc)
}
