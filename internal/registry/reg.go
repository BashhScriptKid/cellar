package registry

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Scope string

const (
	ScopeSystem Scope = "system"
	ScopeUser   Scope = "user"
)

const defaultValueType uint32 = 3 // bare `hex:` is REG_BINARY
const wrapBytes int = 38          // bytes per wrapped hex line

var (
	reKey   = regexp.MustCompile(`^\[(.*)\](?:\s+\d+)?\s*$`)
	reDword = regexp.MustCompile(`^dword:([0-9a-fA-F]{1,8})$`)
	reStr   = regexp.MustCompile(`(?s)^str\(([0-9a-fA-F]+)\):"(.*)"$`)
	reHex   = regexp.MustCompile(`(?s)^hex(?:\(([0-9a-fA-F]+)\))?:(.*)$`)
)

// Value holds a typed Windows registry value payload.
type Value struct {
	Type uint32
	Data []byte
}

func (v Value) Equal(other Value) bool {
	return v.Type == other.Type && bytes.Equal(v.Data, other.Data)
}

func (v Value) Clone() Value {
	return Value{
		Type: v.Type,
		Data: slices.Clone(v.Data),
	}
}

// Key holds metadata attributes (#class, etc.) and named values under a registry path.
type Key struct {
	Attrs  map[string]string
	Values map[string]Value // "" represents the default (@) value
}

func newKey() *Key {
	return &Key{
		Attrs:  make(map[string]string),
		Values: make(map[string]Value),
	}
}

// Reg represents a parsed or canonical Wine registry hive/fragment.
type Reg struct {
	Arch string
	Keys map[string]*Key
}

func New() *Reg {
	return &Reg{
		Keys: make(map[string]*Key),
	}
}

func (r *Reg) Key(name string) *Key {
	k, ok := r.Keys[name]
	if !ok {
		k = newKey()
		r.Keys[name] = k
	}
	return k
}

func (r *Reg) GetValue(key, name string) (Value, bool) {
	k, ok := r.Keys[key]
	if !ok {
		return Value{}, false
	}
	v, ok := k.Values[name]
	return v, ok
}

// ParseFile reads and parses a Wine .reg file from disk.
func ParseFile(path string) (*Reg, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads a Wine .reg stream, joining backslash-continued lines into a normalized Reg tree.
func Parse(r io.Reader) (*Reg, error) {
	lines, err := logicalLines(r)
	if err != nil {
		return nil, err
	}

	reg := New()
	var current *Key

	for _, raw := range lines {
		s := strings.TrimSpace(raw)
		if s == "" || strings.HasPrefix(s, ";") || strings.HasPrefix(s, "WINE REGISTRY") {
			continue
		}

		if m := reKey.FindStringSubmatch(s); m != nil {
			current = reg.Key(unescape(m[1]))
			continue
		}

		if strings.HasPrefix(s, "#") {
			attrLine := s[1:]
			name, val, hasSep := strings.Cut(attrLine, "=")
			name = strings.TrimSpace(name)
			val = strings.TrimSpace(val)
			if name == "arch" {
				reg.Arch = val
			} else if name != "time" && current != nil {
				if hasSep {
					current.Attrs[name] = val
				} else {
					current.Attrs[name] = ""
				}
			}
			continue
		}

		if current == nil {
			return nil, fmt.Errorf("value outside a key: %q", truncate(s, 70))
		}

		var vname, rest string
		if strings.HasPrefix(s, "@=") {
			vname, rest = "", s[2:]
		} else if strings.HasPrefix(s, `"`) {
			i := 1
			for i < len(s) {
				if s[i] == '\\' {
					i += 2
					continue
				}
				if s[i] == '"' {
					break
				}
				i++
			}
			if i >= len(s) || i+1 >= len(s) || s[i+1] != '=' {
				return nil, fmt.Errorf("bad value line: %q", truncate(s, 70))
			}
			vname = unescape(s[1:i])
			rest = s[i+2:]
		} else {
			return nil, fmt.Errorf("bad value line: %q", truncate(s, 70))
		}

		val, err := decodeValue(rest)
		if err != nil {
			return nil, err
		}
		current.Values[vname] = val
	}

	return reg, nil
}

// Dump renders reg in canonical deterministic form (sorted keys/values, no timestamps).
func (r *Reg) Dump() string {
	var b strings.Builder
	b.WriteString("WINE REGISTRY Version 2\n;; canonical form: no timestamps, sorted keys\n")
	if r.Arch != "" {
		fmt.Fprintf(&b, "#arch=%s\n", r.Arch)
	}

	keys := make([]string, 0, len(r.Keys))
	for k := range r.Keys {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, key := range keys {
		entry := r.Keys[key]
		fmt.Fprintf(&b, "\n[%s]\n", escape(key))

		attrs := make([]string, 0, len(entry.Attrs))
		for a := range entry.Attrs {
			attrs = append(attrs, a)
		}
		slices.Sort(attrs)
		for _, a := range attrs {
			fmt.Fprintf(&b, "#%s=%s\n", a, entry.Attrs[a])
		}

		names := make([]string, 0, len(entry.Values))
		for n := range entry.Values {
			names = append(names, n)
		}
		slices.SortFunc(names, compareValueNames)

		for _, name := range names {
			lhs := "@"
			if name != "" {
				lhs = `"` + escape(name) + `"`
			}
			fmt.Fprintf(&b, "%s=%s\n", lhs, encodeValue(entry.Values[name]))
		}
	}

	return b.String()
}

func compareValueNames(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	return strings.Compare(a, b)
}

func logicalLines(r io.Reader) ([]string, error) {
	scanner := bufio.NewScanner(r)
	// Allow very large multi-line binary values
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	var out []string
	var buf strings.Builder

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r\n")
		if buf.Len() > 0 {
			buf.WriteString(strings.TrimLeft(line, " \t"))
			line = buf.String()
			buf.Reset()
		}

		if strings.TrimSpace(line) == "" {
			out = append(out, line)
			continue
		}

		trimmedRight := strings.TrimRight(line, `\`)
		trailingSlashes := len(line) - len(trimmedRight)
		trimmedLeft := strings.TrimLeft(line, " \t")
		if trailingSlashes%2 == 1 && !strings.HasPrefix(trimmedLeft, ";") && !strings.HasPrefix(trimmedLeft, "#") {
			buf.WriteString(line[:len(line)-1])
			continue
		}

		out = append(out, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if buf.Len() > 0 {
		out = append(out, buf.String())
	}
	return out, nil
}

func decodeValue(rest string) (Value, error) {
	rest = strings.TrimSpace(rest)

	if len(rest) >= 2 && strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, `"`) {
		raw := unescape(rest[1 : len(rest)-1])
		return Value{Type: 1, Data: append([]byte(raw), 0)}, nil
	}

	if m := reStr.FindStringSubmatch(rest); m != nil {
		typ, err := strconv.ParseUint(m[1], 16, 32)
		if err != nil {
			return Value{}, err
		}
		raw := unescape(m[2])
		return Value{Type: uint32(typ), Data: append([]byte(raw), 0)}, nil
	}

	if m := reDword.FindStringSubmatch(rest); m != nil {
		n, err := strconv.ParseUint(m[1], 16, 32)
		if err != nil {
			return Value{}, err
		}
		var buf [4]byte
		binary.LittleEndian.PutUint32(buf[:], uint32(n))
		return Value{Type: 4, Data: buf[:]}, nil
	}

	if m := reHex.FindStringSubmatch(rest); m != nil {
		typ := defaultValueType
		if m[1] != "" {
			parsed, err := strconv.ParseUint(m[1], 16, 32)
			if err != nil {
				return Value{}, err
			}
			typ = uint32(parsed)
		}
		fields := strings.FieldsFunc(m[2], func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\r' || r == '\n'
		})
		data := make([]byte, 0, len(fields))
		for _, f := range fields {
			b, err := strconv.ParseUint(f, 16, 8)
			if err != nil {
				return Value{}, fmt.Errorf("invalid hex byte %q: %w", f, err)
			}
			data = append(data, byte(b))
		}
		return Value{Type: typ, Data: data}, nil
	}

	return Value{}, fmt.Errorf("unparsed value: %q", truncate(rest, 70))
}

func encodeValue(v Value) string {
	if (v.Type == 1 || v.Type == 2) && len(v.Data) > 0 && v.Data[len(v.Data)-1] == 0 {
		raw := v.Data[:len(v.Data)-1]
		if !bytes.Contains(raw, []byte{0}) && utf8.Valid(raw) {
			text := string(raw)
			printable := true
			for _, r := range text {
				if r < ' ' && r != '\t' && r != '\n' && r != '\r' {
					printable = false
					break
				}
			}
			if printable {
				body := `"` + escape(text) + `"`
				if v.Type == 1 {
					return body
				}
				return fmt.Sprintf("str(%x):%s", v.Type, body)
			}
		}
	}

	if v.Type == 4 && len(v.Data) == 4 {
		return fmt.Sprintf("dword:%08x", binary.LittleEndian.Uint32(v.Data))
	}

	head := "hex:"
	if v.Type != defaultValueType {
		head = fmt.Sprintf("hex(%x):", v.Type)
	}
	if len(v.Data) == 0 {
		return head
	}

	var chunks []string
	var cur []string
	for i, b := range v.Data {
		cur = append(cur, fmt.Sprintf("%02x", b))
		if len(cur) == wrapBytes && i != len(v.Data)-1 {
			chunks = append(chunks, strings.Join(cur, ",")+`,\`)
			cur = nil
		}
	}
	chunks = append(chunks, strings.Join(cur, ","))
	return head + strings.Join(chunks, "\n  ")
}

func escape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0:
			b.WriteString(`\0`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func unescape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case '\\':
				b.WriteByte('\\')
			case '"':
				b.WriteByte('"')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '0':
				b.WriteByte(0)
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
