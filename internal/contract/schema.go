package contract

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Shapes are the shapes Go types take when encoding/json writes them, in
// the words of JSON Schema. A struct type with a name is told once, under
// its name, and by reference everywhere else.
type Shapes struct {
	named map[string]*Node
	types map[string]reflect.Type
}

var (
	timeType      = reflect.TypeFor[time.Time]()
	rawType       = reflect.TypeFor[json.RawMessage]()
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// Of is the shape of v as an answer. A nil pointer, slice or map says the
// answer may be null; a value that is not nil says it never is.
func (s *Shapes) Of(v any) (*Node, error) {
	t := reflect.TypeOf(v)
	if t == nil {
		return nil, fmt.Errorf("nil has no type to tell the shape of")
	}
	val := reflect.ValueOf(v)
	null := false
	switch t.Kind() {
	case reflect.Pointer:
		null = val.IsNil()
		t = t.Elem()
	case reflect.Slice, reflect.Map:
		null = val.IsNil()
	}
	shape, _, err := s.of(t)
	if err != nil {
		return nil, err
	}
	if null {
		shape = orNull(shape)
	}
	return shape, nil
}

// Named are the shapes told under a name, in the order of their names.
func (s *Shapes) Named() *Node {
	names := make([]string, 0, len(s.named))
	for name := range s.named {
		names = append(names, name)
	}
	sort.Strings(names)
	all := Map()
	for _, name := range names {
		all.Set(name, s.named[name])
	}
	return all
}

// of is the shape of a value of type t that is there, and whether a value
// of the type may be written as null instead.
func (s *Shapes) of(t reflect.Type) (shape *Node, null bool, err error) {
	if t.Kind() == reflect.Pointer {
		shape, _, err = s.of(t.Elem())
		return shape, true, err
	}
	switch {
	case t == timeType:
		return Map("type", "string", "format", "date-time"), false, nil
	case t == rawType:
		return Map(), false, nil
	case t.Implements(jsonMarshaler) || reflect.PointerTo(t).Implements(jsonMarshaler):
		return nil, false, fmt.Errorf("%s writes its own JSON, which the contract cannot read the shape of", t)
	case t.Implements(textMarshaler) || reflect.PointerTo(t).Implements(textMarshaler):
		return Map("type", "string"), false, nil
	}
	switch t.Kind() {
	case reflect.Struct:
		if t.Name() == "" {
			shape, err = s.object(t)
			return shape, false, err
		}
		shape, err = s.name(t)
		return shape, false, err
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return Map("type", "string", "contentEncoding", "base64"), true, nil
		}
		items, err := s.inside(t.Elem())
		return Map("type", "array", "items", items), t.Kind() == reflect.Slice, err
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, false, fmt.Errorf("%s: the contract knows maps by a string only", t)
		}
		values, err := s.inside(t.Elem())
		return Map("type", "object", "additionalProperties", values), true, err
	case reflect.Interface:
		return Map(), false, nil
	case reflect.String:
		return Map("type", "string"), false, nil
	case reflect.Bool:
		return Map("type", "boolean"), false, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return Map("type", "integer"), false, nil
	case reflect.Float32, reflect.Float64:
		return Map("type", "number"), false, nil
	}
	return nil, false, fmt.Errorf("the contract has no shape for %s", t)
}

// inside is the shape of an item of a list or a value of a map, which is
// always written: null when it is a nil slice or map. A pointer there is
// told as what it points to, since labd keeps no nil in a list.
func (s *Shapes) inside(t reflect.Type) (*Node, error) {
	shape, null, err := s.of(t)
	if err == nil && null && t.Kind() != reflect.Pointer {
		shape = orNull(shape)
	}
	return shape, err
}

// name tells the struct type t under its name, once, and answers the
// reference to it.
func (s *Shapes) name(t reflect.Type) (*Node, error) {
	runes := []rune(t.Name())
	runes[0] = unicode.ToUpper(runes[0])
	name := string(runes)
	if strings.ContainsAny(name, "[]") {
		return nil, fmt.Errorf("%s: the contract has no name for a generic type", t)
	}
	ref := Map("$ref", "#/components/schemas/"+name)
	if known, ok := s.types[name]; ok {
		if known != t {
			return nil, fmt.Errorf("%s and %s would both be %s in the contract", known, t, name)
		}
		return ref, nil
	}
	if s.named == nil {
		s.named, s.types = map[string]*Node{}, map[string]reflect.Type{}
	}
	s.types[name], s.named[name] = t, Map()
	shape, err := s.object(t)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	*s.named[name] = *shape
	return ref, nil
}

// object is the shape of a struct: the members encoding/json writes, in
// its order, and among them the ones it always writes.
func (s *Shapes) object(t reflect.Type) (*Node, error) {
	members, required := Map(), []string{}
	if err := s.members(t, members, &required, nil); err != nil {
		return nil, err
	}
	shape := Map("type", "object", "properties", members)
	if len(required) > 0 {
		shape.Set("required", required)
	}
	return shape.Set("additionalProperties", false), nil
}

func (s *Shapes) members(t reflect.Type, members *Node, required *[]string, hidden map[string]bool) error {
	// A struct's own member hides one of the same name in a struct it embeds.
	own := map[string]bool{}
	for name := range hidden {
		own[name] = true
	}
	for i := range t.NumField() {
		if name, embedded := written(t.Field(i)); !embedded && name != "" {
			own[name] = true
		}
	}
	for i := range t.NumField() {
		f := t.Field(i)
		name, embedded := written(f)
		if embedded {
			inner, always := f.Type, required
			if inner.Kind() == reflect.Pointer {
				// A nil pointer writes none of the struct's members.
				inner, always = inner.Elem(), new([]string)
			}
			if err := s.members(inner, members, always, own); err != nil {
				return err
			}
			continue
		}
		if name == "" || hidden[name] {
			continue
		}
		if members.Get(name) != nil {
			return fmt.Errorf("two members are written as %q", name)
		}
		_, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		if strings.Contains(","+options+",", ",string,") {
			return fmt.Errorf("member %s is written as text by its tag, which the contract cannot say", name)
		}
		shape, null, err := s.of(f.Type)
		if err != nil {
			return fmt.Errorf("member %s: %w", name, err)
		}
		if !leftOut(f.Type, options) {
			*required = append(*required, name)
			if null {
				shape = orNull(shape)
			}
		}
		members.Set(name, shape)
	}
	return nil
}

// written is the name encoding/json writes the member f under, "" for one
// it never writes; or that f is a struct embedded without a name, whose
// members are written as the outer struct's own.
func written(f reflect.StructField) (name string, embedded bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", false
	}
	name, _, _ = strings.Cut(tag, ",")
	if f.Anonymous && name == "" {
		inner := f.Type
		if inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		if inner.Kind() == reflect.Struct && inner != timeType {
			return "", true
		}
	}
	if !f.IsExported() {
		return "", false
	}
	return orName(name, f.Name), false
}

// leftOut is whether encoding/json may leave a member of type t out, given
// its tag's options: omitempty does so for what has an empty value, which a
// struct never has; omitzero for any zero value.
func leftOut(t reflect.Type, options string) bool {
	options = "," + options + ","
	if strings.Contains(options, ",omitzero,") {
		return true
	}
	if !strings.Contains(options, ",omitempty,") {
		return false
	}
	switch t.Kind() {
	case reflect.Struct:
		return false
	case reflect.Array:
		return t.Len() == 0
	}
	return true
}

func orName(tagged, field string) string {
	if tagged != "" {
		return tagged
	}
	return field
}

// orNull is shape or null.
func orNull(shape *Node) *Node {
	switch kind := shape.Get("type"); {
	case len(shape.Keys()) == 0:
		return shape
	case kind != nil && kind.isScalar():
		with := Map()
		for _, key := range shape.Keys() {
			with.Set(key, shape.Get(key))
		}
		return with.Set("type", Flow(kind.scalar.(string), "null"))
	case kind != nil:
		return shape
	}
	return Map("anyOf", List(shape, Map("type", "null")))
}
