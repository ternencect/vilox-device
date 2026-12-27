package contracts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

type closedSchemaLoader struct{}

func (closedSchemaLoader) Load(string) (any, error) {
	return nil, errors.New("EXTERNAL_SCHEMA_RESOURCE_FORBIDDEN")
}

//go:embed schema.json
var schemaBytes []byte
var schemas sync.Map

func Validate(def string, value any) error {
	_, err := validate(def, value)
	return err
}

func validate(def string, value any) (any, error) {
	var schema *jsonschema.Schema
	if v, ok := schemas.Load(def); ok {
		schema = v.(*jsonschema.Schema)
	} else {
		var doc map[string]any
		if err := json.Unmarshal(schemaBytes, &doc); err != nil {
			return nil, err
		}
		doc["$ref"] = "#/$defs/" + def
		c := jsonschema.NewCompiler()
		c.UseLoader(closedSchemaLoader{})
		if err := c.AddResource("https://dev.vilox.engine/validate", doc); err != nil {
			return nil, err
		}
		s, err := c.Compile("https://dev.vilox.engine/validate")
		if err != nil {
			return nil, err
		}
		schema = s
		schemas.Store(def, s)
	}
	b, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var decoded any
	if err = dec.Decode(&decoded); err != nil {
		return nil, err
	}
	return decoded, schema.Validate(decoded)
}

var ErrActSelectorUnsupported = errors.New("NATIVE_ACT_SELECTOR_UNSUPPORTED")

// ValidateActRequest checks the normalized wire value so typed Go targets,
// raw JSON and maps follow the same rules. Relation axes supported by the
// observation interpreter require explicit support from the writing peer.
func ValidateActRequest(value any, support *NativeActSupport) error {
	decoded, err := validate("NativeActRequest", value)
	if err != nil {
		return errors.New("NATIVE_ACT_REQUEST_INVALID")
	}
	var operators []string
	if support != nil {
		operators = support.SelectorOperators
	}
	return checkActRelations(decoded, operators)
}

func checkActRelations(value any, operators []string) error {
	switch node := value.(type) {
	case map[string]any:
		kind, _ := node["kind"].(string)
		switch kind {
		case "child", "ancestor", "sibling":
			if !slices.Contains(operators, kind) {
				return fmt.Errorf("%w: %s", ErrActSelectorUnsupported, kind)
			}
		}
		for _, child := range node {
			if err := checkActRelations(child, operators); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range node {
			if err := checkActRelations(child, operators); err != nil {
				return err
			}
		}
	}
	return nil
}
