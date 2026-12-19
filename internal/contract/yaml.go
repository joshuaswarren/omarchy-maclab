// Package contract writes the lab's API contract: the YAML of
// api/openapi.yaml, and in it the shapes labd's Go types take as JSON. Its
// one reader is the test that holds labd and that file together.
package contract

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Node is one value of the contract: a mapping, a list or a scalar. It is
// written as YAML in one fixed way, so that the file can be compared with
// what labd gives byte for byte and read back line by line.
type Node struct {
	pairs  []pair
	items  []*Node
	scalar any
	list   bool
	flow   bool
}

type pair struct {
	key   string
	value *Node
	above string
}

// Map is a mapping of the keys and values given in turn, in that order. A
// value is a *Node, a string, a bool, an int or a []string.
func Map(keysAndValues ...any) *Node {
	n := &Node{}
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		n.Set(keysAndValues[i].(string), keysAndValues[i+1])
	}
	return n
}

// List is a list with one item to a line.
func List(items ...any) *Node {
	n := &Node{list: true}
	for _, it := range items {
		n.Add(it)
	}
	return n
}

// Flow is a list of scalars on one line.
func Flow[T string | int](items ...T) *Node {
	n := &Node{list: true, flow: true}
	for _, it := range items {
		n.Add(it)
	}
	return n
}

// Set gives key the value v, after the keys the mapping already has.
func (n *Node) Set(key string, v any) *Node {
	for i := range n.pairs {
		if n.pairs[i].key == key {
			n.pairs[i].value = nodeOf(v)
			return n
		}
	}
	n.pairs = append(n.pairs, pair{key: key, value: nodeOf(v)})
	return n
}

// Above writes comment on a line of its own above key.
func (n *Node) Above(key, comment string) *Node {
	for i := range n.pairs {
		if n.pairs[i].key == key {
			n.pairs[i].above = comment
		}
	}
	return n
}

// Add puts v at the end of the list.
func (n *Node) Add(v any) *Node {
	n.items = append(n.items, nodeOf(v))
	return n
}

// Get is the value of key, or nil.
func (n *Node) Get(key string) *Node {
	for _, p := range n.pairs {
		if p.key == key {
			return p.value
		}
	}
	return nil
}

// Keys are the mapping's keys in order.
func (n *Node) Keys() []string {
	keys := make([]string, len(n.pairs))
	for i, p := range n.pairs {
		keys[i] = p.key
	}
	return keys
}

func nodeOf(v any) *Node {
	switch v := v.(type) {
	case *Node:
		return v
	case []string:
		return List().addAll(v)
	}
	return &Node{scalar: v}
}

func (n *Node) addAll(items []string) *Node {
	for _, it := range items {
		n.Add(it)
	}
	return n
}

func (n *Node) isScalar() bool { return n.scalar != nil }

// YAML is the node as the contract's file has it.
func (n *Node) YAML() string {
	var b strings.Builder
	n.write(&b, "")
	return b.String()
}

func (n *Node) write(b *strings.Builder, pad string) {
	for _, p := range n.pairs {
		if p.above != "" {
			fmt.Fprintf(b, "\n%s# %s\n", pad, p.above)
		}
		b.WriteString(pad + plainOr(p.key, plainKey) + ":")
		p.value.after(b, pad)
	}
	for _, it := range n.items {
		b.WriteString(pad + "-")
		if !it.list && !it.isScalar() && len(it.pairs) > 0 {
			var inner strings.Builder
			it.write(&inner, pad+"  ")
			b.WriteString(" " + strings.TrimPrefix(inner.String(), pad+"  "))
			continue
		}
		it.after(b, pad)
	}
}

// after writes n as what follows "key:" or "-".
func (n *Node) after(b *strings.Builder, pad string) {
	switch {
	case n.isScalar():
		b.WriteString(" " + scalar(n.scalar) + "\n")
	case n.list && len(n.items) == 0:
		b.WriteString(" []\n")
	case !n.list && len(n.pairs) == 0:
		b.WriteString(" {}\n")
	case n.flow:
		items := make([]string, len(n.items))
		for i, it := range n.items {
			items[i] = scalar(it.scalar)
		}
		b.WriteString(" [" + strings.Join(items, ", ") + "]\n")
	default:
		b.WriteString("\n")
		n.write(b, pad+"  ")
	}
}

var (
	plainKey   = regexp.MustCompile(`^[A-Za-z_$/][A-Za-z0-9_./{}$-]*$`)
	plainValue = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	// notText are the words YAML reads as something other than text.
	notText = regexp.MustCompile(`(?i)^(true|false|null|yes|no|on|off|y|n)$`)
)

func scalar(v any) string {
	switch v := v.(type) {
	case string:
		return plainOr(v, plainValue)
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	}
	panic(fmt.Sprintf("the contract has no way to write a %T", v))
}

func plainOr(s string, plain *regexp.Regexp) string {
	if plain.MatchString(s) && !notText.MatchString(s) {
		return s
	}
	return strconv.Quote(s)
}

// Items are the list's items.
func (n *Node) Items() []*Node { return n.items }
