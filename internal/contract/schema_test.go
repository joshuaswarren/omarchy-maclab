package contract

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type plain struct {
	Name  string  `json:"name"`
	Count int     `json:"count,omitempty"`
	Ratio float64 `json:"ratio"`
	On    bool    `json:"on,omitempty"`
	Skip  string  `json:"-"`
	Bare  string
	inner string
}

func shapeOf(t *testing.T, shapes *Shapes, v any) string {
	t.Helper()
	shape, err := shapes.Of(v)
	if err != nil {
		t.Fatal(err)
	}
	return shape.YAML()
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", what, got, want)
	}
}

// A struct is an object with the members encoding/json writes, in its
// order, and the ones it always writes are required.
func TestAStructIsAnObjectOfItsMembers(t *testing.T) {
	var shapes Shapes
	same(t, "a struct with a name", shapeOf(t, &shapes, plain{}), "$ref: \"#/components/schemas/Plain\"\n")
	same(t, "the shape of plain", shapes.Named().Get("Plain").YAML(), `type: object
properties:
  name:
    type: string
  count:
    type: integer
  ratio:
    type: number
  "on":
    type: boolean
  Bare:
    type: string
required:
  - name
  - ratio
  - Bare
additionalProperties: false
`)
}

type inner struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type outer struct {
	Kind string `json:"kind,omitempty"`
	inner
	When    time.Time         `json:"when"`
	Since   time.Time         `json:"since,omitzero"`
	Always  time.Time         `json:"always,omitempty"`
	Next    *outer            `json:"next"`
	Maybe   *inner            `json:"maybe,omitempty"`
	Lines   []string          `json:"lines"`
	Some    []string          `json:"some,omitempty"`
	Words   map[string]string `json:"words"`
	Raw     json.RawMessage   `json:"raw,omitempty"`
	Any     any               `json:"any"`
	Bytes   []byte            `json:"bytes,omitempty"`
	Nothing struct{}          `json:"nothing"`
}

// What encoding/json writes as null is null in the shape, what it leaves
// out is not required, and a struct's own member hides an embedded one.
func TestNullsAndWhatIsLeftOutFollowEncodingJSON(t *testing.T) {
	var shapes Shapes
	shapeOf(t, &shapes, outer{})
	same(t, "the shape of outer", shapes.Named().Get("Outer").YAML(), `type: object
properties:
  kind:
    type: string
  id:
    type: string
  when:
    type: string
    format: date-time
  since:
    type: string
    format: date-time
  always:
    type: string
    format: date-time
  next:
    anyOf:
      - $ref: "#/components/schemas/Outer"
      - type: "null"
  maybe:
    $ref: "#/components/schemas/Inner"
  lines:
    type: [array, "null"]
    items:
      type: string
  some:
    type: array
    items:
      type: string
  words:
    type: [object, "null"]
    additionalProperties:
      type: string
  raw: {}
  any: {}
  bytes:
    type: string
    contentEncoding: base64
  nothing:
    type: object
    properties: {}
    additionalProperties: false
required:
  - id
  - when
  - always
  - next
  - lines
  - words
  - any
  - nothing
additionalProperties: false
`)
	// The proof that the shape is what encoding/json does.
	written, err := json.Marshal(outer{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"","when":"0001-01-01T00:00:00Z","always":"0001-01-01T00:00:00Z","next":null,"lines":null,"words":null,"any":null,"nothing":{}}`
	if string(written) != want {
		t.Errorf("encoding/json writes an empty outer as %s", written)
	}
}

// A pointer to a time is a time that may be null, or be left out.
func TestAPointerToATimeIsATime(t *testing.T) {
	var shapes Shapes
	same(t, "two times", shapeOf(t, &shapes, struct {
		At  *time.Time `json:"at"`
		Opt *time.Time `json:"opt,omitempty"`
	}{}), `type: object
properties:
  at:
    type: [string, "null"]
    format: date-time
  opt:
    type: string
    format: date-time
required:
  - at
additionalProperties: false
`)
}

// A struct embedded by pointer may be nil, so none of its members is
// always written; and only a slice of bytes is written as base64.
func TestAnEmbeddedPointerAndAnArrayOfBytes(t *testing.T) {
	var shapes Shapes
	same(t, "the struct", shapeOf(t, &shapes, struct {
		*inner
		Sum [2]byte `json:"sum"`
	}{}), `type: object
properties:
  id:
    type: string
  kind:
    type: string
  sum:
    type: array
    items:
      type: integer
required:
  - sum
additionalProperties: false
`)
	written, err := json.Marshal(struct {
		*inner
		Sum [2]byte `json:"sum"`
	}{})
	if err != nil || string(written) != `{"sum":[0,0]}` {
		t.Errorf("encoding/json writes it as %s: %v", written, err)
	}
}

// An answer that is a nil pointer, slice or map may be null; one that is
// not nil never is.
func TestAnAnswerMayBeNullOnlyWhenItsValueIsNil(t *testing.T) {
	var shapes Shapes
	same(t, "a list that is never null", shapeOf(t, &shapes, []inner{}), "type: array\nitems:\n  $ref: \"#/components/schemas/Inner\"\n")
	same(t, "a list that may be null", shapeOf(t, &shapes, []inner(nil)), "type: [array, \"null\"]\nitems:\n  $ref: \"#/components/schemas/Inner\"\n")
	same(t, "a struct that is always there", shapeOf(t, &shapes, &inner{}), "$ref: \"#/components/schemas/Inner\"\n")
	same(t, "a struct that may be null", shapeOf(t, &shapes, (*inner)(nil)), "anyOf:\n  - $ref: \"#/components/schemas/Inner\"\n  - type: \"null\"\n")
	same(t, "a list of pointers", shapeOf(t, &shapes, []*inner{}), "type: array\nitems:\n  $ref: \"#/components/schemas/Inner\"\n")
	same(t, "a list of lists", shapeOf(t, &shapes, [][]string{}), "type: array\nitems:\n  type: [array, \"null\"]\n  items:\n    type: string\n")
}

type asText struct{ n int }

func (a asText) MarshalText() ([]byte, error) { return []byte("x"), nil }

type ownJSON struct{ n int }

func (o ownJSON) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

// A type that writes itself as text is text. One that writes its own JSON
// is refused: no reflection reads what it writes.
func TestATypeThatWritesItsOwnJSONIsRefused(t *testing.T) {
	var shapes Shapes
	same(t, "a type written as text", shapeOf(t, &shapes, struct {
		Rule asText `json:"rule"`
	}{}), "type: object\nproperties:\n  rule:\n    type: string\nrequired:\n  - rule\nadditionalProperties: false\n")
	if _, err := shapes.Of([]ownJSON{}); err == nil || !strings.Contains(err.Error(), "writes its own JSON") {
		t.Errorf("a type that writes its own JSON was given a shape: %v", err)
	}
}

// Two types of one name cannot both be told under it.
func TestTwoTypesOfOneNameAreRefused(t *testing.T) {
	var shapes Shapes
	shapeOf(t, &shapes, inner{})
	type inner struct {
		Other int `json:"other"`
	}
	if _, err := shapes.Of(inner{}); err == nil || !strings.Contains(err.Error(), "would both be Inner") {
		t.Errorf("a second type called inner was told: %v", err)
	}
}

// Text that YAML would read as something else is quoted, and so is a key
// that is a number.
func TestYAMLQuotesWhatWouldNotReadAsText(t *testing.T) {
	doc := Map("openapi", "3.1.0", "on", "no", "200", Map(), "tags", Flow("fleet", "Signed in, no role"), "none", List(), "rows", List(Map("route", "GET /macs", "ticket", 140, "page", "")))
	doc.Above("rows", "the rows")
	same(t, "the document", doc.YAML(), `openapi: "3.1.0"
"on": "no"
"200": {}
tags: [fleet, "Signed in, no role"]
none: []

# the rows
rows:
  - route: "GET /macs"
    ticket: 140
    page: ""
`)
}

// A value conforms when encoding/json could have written it from the type,
// and what differs is named.
func TestAValueConformsToTheShapeOfItsType(t *testing.T) {
	var shapes Shapes
	shape, err := shapes.Of([]outer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ value, differs string }{
		{`[{"id":"a","when":"2026-01-02T03:04:05Z","always":"2026-01-02T03:04:05Z","next":null,"lines":null,"words":{"a":"b"},"any":{"x":1},"nothing":{}}]`, ""},
		{`[{"id":"a","when":"","always":"","next":{"id":"b","when":"","always":"","next":null,"lines":["x"],"words":null,"any":1,"nothing":{}},"lines":[],"words":null,"any":null,"nothing":{},"maybe":{"id":"c","kind":"k"}}]`, ""},
		{`null`, "is not array"},
		{`[{"when":"","always":"","next":null,"lines":null,"words":null,"any":null,"nothing":{}}]`, "member id is missing"},
		{`[{"id":1,"when":"","always":"","next":null,"lines":null,"words":null,"any":null,"nothing":{}}]`, "member id: 1 is not string"},
		{`[{"id":"a","when":"","always":"","next":null,"lines":null,"words":null,"any":null,"nothing":{},"new":true}]`, "member new is not in the shape"},
		{`[{"id":"a","when":"","always":"","next":null,"lines":[1],"words":null,"any":null,"nothing":{}}]`, "member lines: item 0: 1 is not string"},
		{`[{"id":"a","when":"","always":"","next":null,"lines":null,"words":{"a":2},"any":null,"nothing":{}}]`, "member words: member a: 2 is not string"},
		{`[{"id":"a","when":"","always":"","next":null,"lines":null,"words":null,"any":null,"nothing":{},"maybe":null}]`, "member maybe: Inner: <nil> is not object"},
	} {
		var v any
		if err := json.Unmarshal([]byte(c.value), &v); err != nil {
			t.Fatal(err)
		}
		err := Conforms(shape, shapes.Named(), v)
		switch {
		case c.differs == "" && err != nil:
			t.Errorf("%s does not conform: %v", c.value, err)
		case c.differs != "" && (err == nil || !strings.Contains(err.Error(), c.differs)):
			t.Errorf("%s: %v, want %q", c.value, err, c.differs)
		}
	}
}
