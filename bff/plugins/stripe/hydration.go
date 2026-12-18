package stripe

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Stripe's pages embed their data in a <script id="__NAUTILUS_HYDRATION_DATA__">
// tag, as JSON in the "seroval" serialization format: every value is a node
// like {"t":1,"s":"text"}. decodeHydration turns the node tree back into plain
// values (maps, slices, strings, float64s, bools, nil), so it can be
// re-marshaled into ordinary structs.

const hydrationMarker = `<script id="__NAUTILUS_HYDRATION_DATA__"`

type serovalNode struct {
	T int             `json:"t"`
	I *int            `json:"i"`
	S json.RawMessage `json:"s"`
	A []*serovalNode  `json:"a"`
	P *struct {
		K []string       `json:"k"`
		V []*serovalNode `json:"v"`
	} `json:"p"`
}

// hydrationData finds the hydration script in page and decodes it.
func hydrationData(page string) (any, error) {
	i := strings.Index(page, hydrationMarker)
	if i < 0 {
		return nil, fmt.Errorf("no __NAUTILUS_HYDRATION_DATA__ in the page; the page may have changed")
	}
	page = page[i:]
	start := strings.Index(page, ">")
	end := strings.Index(page, "</script>")
	if start < 0 || end < start {
		return nil, fmt.Errorf("unterminated __NAUTILUS_HYDRATION_DATA__; the page may have changed")
	}
	var root serovalNode
	if err := json.Unmarshal([]byte(page[start+1:end]), &root); err != nil {
		return nil, fmt.Errorf("couldn't read __NAUTILUS_HYDRATION_DATA__: %w", err)
	}
	d := &serovalDecoder{refs: map[int]any{}}
	return d.decode(&root, 0)
}

type serovalDecoder struct{ refs map[int]any }

const maxSerovalDepth = 200

func (d *serovalDecoder) decode(n *serovalNode, depth int) (any, error) {
	if n == nil {
		return nil, nil
	}
	if depth > maxSerovalDepth {
		return nil, fmt.Errorf("__NAUTILUS_HYDRATION_DATA__ is nested too deeply")
	}
	switch n.T {
	case 0: // number
		var f float64
		if err := json.Unmarshal(n.S, &f); err != nil {
			return nil, fmt.Errorf("bad number in __NAUTILUS_HYDRATION_DATA__: %s", n.S)
		}
		return f, nil
	case 1: // string, with JavaScript escapes ("\n", "\x3C")
		var s string
		if err := json.Unmarshal(n.S, &s); err != nil {
			return nil, fmt.Errorf("bad string in __NAUTILUS_HYDRATION_DATA__: %s", n.S)
		}
		return unescapeJS(s), nil
	case 2: // constant
		var c int
		json.Unmarshal(n.S, &c)
		switch c {
		case 2:
			return true, nil
		case 3:
			return false, nil
		}
		return nil, nil // null, undefined, -0, NaN, ±Infinity
	case 4: // reference to an earlier node
		if n.I != nil {
			return d.refs[*n.I], nil
		}
		return nil, nil
	case 9: // array
		out := make([]any, len(n.A))
		d.remember(n, out)
		for i, x := range n.A {
			v, err := d.decode(x, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case 10: // object
		out := map[string]any{}
		d.remember(n, out)
		if n.P != nil {
			for i, k := range n.P.K {
				if i >= len(n.P.V) {
					break
				}
				v, err := d.decode(n.P.V[i], depth+1)
				if err != nil {
					return nil, err
				}
				out[k] = v
			}
		}
		return out, nil
	}
	return nil, nil // types this plugin doesn't use (dates, maps, promises...)
}

func (d *serovalDecoder) remember(n *serovalNode, v any) {
	if n.I != nil {
		d.refs[*n.I] = v
	}
}

// unescapeJS undoes the escapes seroval writes in strings.
func unescapeJS(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch c := s[i]; c {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'x', 'u':
			width := 2
			if c == 'u' {
				width = 4
			}
			if i+width < len(s) {
				if r, err := strconv.ParseUint(s[i+1:i+1+width], 16, 32); err == nil {
					b.WriteRune(rune(r))
					i += width
					continue
				}
			}
			b.WriteByte(c)
		default: // \\ \" \' and anything else: the character itself
			b.WriteByte(c)
		}
	}
	return b.String()
}

// findKey returns the first value stored under key in any map within v
// (depth first), and whether it was found.
func findKey(v any, key string, depth int) (any, bool) {
	if depth > maxSerovalDepth {
		return nil, false
	}
	switch x := v.(type) {
	case map[string]any:
		if val, ok := x[key]; ok {
			return val, true
		}
		for _, child := range x {
			if val, ok := findKey(child, key, depth+1); ok {
				return val, true
			}
		}
	case []any:
		for _, child := range x {
			if val, ok := findKey(child, key, depth+1); ok {
				return val, true
			}
		}
	}
	return nil, false
}
