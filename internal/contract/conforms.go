package contract

import (
	"fmt"
	"math"
	"strings"
)

// Conforms reports how v differs from shape, nil when it has it. v is a
// JSON value as encoding/json reads one into an any, and named are the
// shapes told by name.
func Conforms(shape, named *Node, v any) error {
	if ref := shape.Get("$ref"); ref != nil {
		name := ref.scalar.(string)
		name = name[strings.LastIndex(name, "/")+1:]
		told := named.Get(name)
		if told == nil {
			return fmt.Errorf("no shape is told as %s", name)
		}
		if err := Conforms(told, named, v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	if anyOf := shape.Get("anyOf"); anyOf != nil {
		var last error
		for _, one := range anyOf.items {
			if last = Conforms(one, named, v); last == nil {
				return nil
			}
		}
		return last
	}
	kind := shape.Get("type")
	if kind == nil {
		return nil
	}
	kinds := []string{}
	if kind.isScalar() {
		kinds = append(kinds, kind.scalar.(string))
	}
	for _, k := range kind.items {
		kinds = append(kinds, k.scalar.(string))
	}
	for _, k := range kinds {
		switch v := v.(type) {
		case nil:
			if k == "null" {
				return nil
			}
		case string:
			if k == "string" {
				return nil
			}
		case bool:
			if k == "boolean" {
				return nil
			}
		case float64:
			if k == "number" || k == "integer" && v == math.Trunc(v) {
				return nil
			}
		case []any:
			if k == "array" {
				for i, item := range v {
					if err := Conforms(shape.Get("items"), named, item); err != nil {
						return fmt.Errorf("item %d: %w", i, err)
					}
				}
				return nil
			}
		case map[string]any:
			if k == "object" {
				return members(shape, named, v)
			}
		}
	}
	return fmt.Errorf("%v is not %s", v, strings.Join(kinds, " or "))
}

func members(shape, named *Node, v map[string]any) error {
	if required := shape.Get("required"); required != nil {
		for _, name := range required.items {
			if _, ok := v[name.scalar.(string)]; !ok {
				return fmt.Errorf("member %s is missing", name.scalar)
			}
		}
	}
	for name, value := range v {
		of := shape.Get("additionalProperties")
		if told := shape.Get("properties"); told != nil && told.Get(name) != nil {
			of = told.Get(name)
		}
		switch {
		case of == nil:
			continue
		case of.scalar == false:
			return fmt.Errorf("member %s is not in the shape", name)
		}
		if err := Conforms(of, named, value); err != nil {
			return fmt.Errorf("member %s: %w", name, err)
		}
	}
	return nil
}
