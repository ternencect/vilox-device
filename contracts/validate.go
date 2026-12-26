package contracts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	"sync"
)

type closedSchemaLoader struct{}

func (closedSchemaLoader) Load(string) (any, error) {
	return nil, errors.New("EXTERNAL_SCHEMA_RESOURCE_FORBIDDEN")
}

//go:embed schema.json
var schemaBytes []byte
var schemas sync.Map

func Validate(def string, value any) error {
	var schema *jsonschema.Schema
	if v, ok := schemas.Load(def); ok {
		schema = v.(*jsonschema.Schema)
	} else {
		var doc map[string]any
		if err := json.Unmarshal(schemaBytes, &doc); err != nil {
			return err
		}
		doc["$ref"] = "#/$defs/" + def
		c := jsonschema.NewCompiler()
		c.UseLoader(closedSchemaLoader{})
		if err := c.AddResource("https://dev.vilox.engine/validate", doc); err != nil {
			return err
		}
		s, err := c.Compile("https://dev.vilox.engine/validate")
		if err != nil {
			return err
		}
		schema = s
		schemas.Store(def, s)
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var decoded any
	if err = dec.Decode(&decoded); err != nil {
		return err
	}
	return schema.Validate(decoded)
}
