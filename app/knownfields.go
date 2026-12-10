package app

import (
	"fmt"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

var yamlUnmarshaler = reflect.TypeFor[yaml.Unmarshaler]()

// checkKnownFields reports the first mapping key below node that no field
// of t takes - what yaml's KnownFields does when decoding bytes, done on the
// tree instead, so that line numbers stay those of the user's file even
// after ${VAR} expansion. Mismatches of shape (a list where a map belongs)
// are left to the decoder to report.
func checkKnownFields(node *yaml.Node, t reflect.Type) error {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if t.Implements(yamlUnmarshaler) || reflect.PointerTo(t).Implements(yamlUnmarshaler) {
		return nil
	}

	switch t.Kind() {
	case reflect.Pointer:
		return checkKnownFields(node, t.Elem())
	case reflect.Slice, reflect.Array:
		if node.Kind != yaml.SequenceNode {
			return nil
		}
		for _, item := range node.Content {
			if err := checkKnownFields(item, t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Map:
		if node.Kind != yaml.MappingNode {
			return nil
		}
		for i := 1; i < len(node.Content); i += 2 {
			if err := checkKnownFields(node.Content[i], t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Struct:
		if node.Kind != yaml.MappingNode {
			return nil
		}
		fields, takesAnyKey := yamlFields(t)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			fieldType, known := fields[key.Value]
			switch {
			case known:
				if err := checkKnownFields(node.Content[i+1], fieldType); err != nil {
					return err
				}
			case !takesAnyKey && key.Tag != "!!merge":
				return fmt.Errorf("line %d: field %s not found in type %s", key.Line, key.Value, t)
			}
		}
	}
	return nil
}

// yamlFields maps the keys struct type t takes to their field types, the
// way yaml names them. takesAnyKey is set by an inline map, which collects
// every key no field takes.
func yamlFields(t reflect.Type) (fields map[string]reflect.Type, takesAnyKey bool) {
	fields = map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if name == "-" {
			continue
		}
		if strings.Contains(options, "inline") {
			if field.Type.Kind() == reflect.Map {
				takesAnyKey = true
				continue
			}
			inlined, inlinedTakesAnyKey := yamlFields(field.Type)
			for key, fieldType := range inlined {
				fields[key] = fieldType
			}
			takesAnyKey = takesAnyKey || inlinedTakesAnyKey
			continue
		}
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		fields[name] = field.Type
	}
	return fields, takesAnyKey
}
