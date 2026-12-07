package registry_test

import (
	"bytes"
	"strings"
	"testing"

	"Cellar/internal/registry"
)

// canonicalTEXT is a realistic Wine-shaped hive body: escaped key names,
// attributes, the default value, a wrapped binary blob and every scalar type.
const canonicalTEXT = `WINE REGISTRY Version 2
;; comment line

#arch=win64

[Software\\App\\Settings] 1700000000
#class="3e7a"
@="default value"
"Name"="Registry Test"
"Count"=dword:0000002a
"Custom"=str(2):"unicode-ish"
"Blob"=hex:01,02,03
"TypedBlob"=hex(b):00,11,22,33,44,55,66,77
`

func TestParseTypesAndAttrs(t *testing.T) {
	reg, err := registry.Parse(strings.NewReader(canonicalTEXT))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if reg.Arch != "win64" {
		t.Fatalf("arch = %q, want win64", reg.Arch)
	}

	key := `Software\App\Settings`
	k, ok := reg.Keys[key]
	if !ok {
		t.Fatalf("missing key %q; have %v", key, keysOf(reg))
	}

	// a timestamp on the key line must not become an attribute
	if _, bad := k.Attrs["time"]; bad {
		t.Fatalf("timestamp leaked into attrs: %v", k.Attrs)
	}
	if got := k.Attrs["class"]; got != `"3e7a"` {
		t.Fatalf("attr class = %q, want %q", got, `"3e7a"`)
	}

	cases := []struct {
		name string
		typ  uint32
		data []byte
	}{
		{"", 1, append([]byte("default value"), 0)},
		{"Name", 1, append([]byte("Registry Test"), 0)},
		{"Count", 4, []byte{0x2a, 0, 0, 0}},
		{"Custom", 2, append([]byte("unicode-ish"), 0)},
		{"Blob", 3, []byte{1, 2, 3}},
		{"TypedBlob", 0xb, []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77}},
	}
	for _, c := range cases {
		v, ok := k.Values[c.name]
		if !ok {
			t.Errorf("value %q missing", c.name)
			continue
		}
		if v.Type != c.typ {
			t.Errorf("value %q type = %#x, want %#x", c.name, v.Type, c.typ)
		}
		if !bytes.Equal(v.Data, c.data) {
			t.Errorf("value %q data = %x, want %x", c.name, v.Data, c.data)
		}
	}
}

func TestParseContinuationAndEscapes(t *testing.T) {
	in := `WINE REGISTRY Version 2
#arch=win64

[Software\\App] 1
"Path"="C:\\Program Files\\App"
"Quote"="say \"hi\""
"Wrapped"=hex:00,01,02,03,04,05,06,07,\
  08,09,0a,0b,0c,0d,0e,0f
`
	reg, err := registry.Parse(strings.NewReader(in))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	k := reg.Keys[`Software\App`]
	if k == nil {
		t.Fatalf("missing escaped key; have %v", keysOf(reg))
	}

	if got, _ := reg.GetValue(`Software\App`, "Path"); string(strings.TrimRight(string(got.Data), "\x00")) != `C:\Program Files\App` {
		t.Fatalf("Path = %q", got.Data)
	}
	if got, _ := reg.GetValue(`Software\App`, "Quote"); strings.TrimRight(string(got.Data), "\x00") != `say "hi"` {
		t.Fatalf("Quote = %q", got.Data)
	}
	blob, _ := reg.GetValue(`Software\App`, "Wrapped")
	if len(blob.Data) != 16 {
		t.Fatalf("wrapped hex data length = %d, want 16", len(blob.Data))
	}
	if blob.Data[15] != 0x0f {
		t.Fatalf("wrapped hex last byte = %#x, want 0x0f", blob.Data[15])
	}
}

func TestDumpIsCanonicalAndIdempotent(t *testing.T) {
	// Unsorted input, duplicate key sections and an out-of-order value list.
	in := `WINE REGISTRY Version 2
#arch=win64

[Zeta]
"b"=dword:00000002
"a"=dword:00000001

[Alpha]
"k"="v"

[Zeta]
"c"=dword:00000003
`
	reg, err := registry.Parse(strings.NewReader(in))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	d1 := reg.Dump()
	if strings.Index(d1, "[Alpha]") > strings.Index(d1, "[Zeta]") {
		t.Fatalf("keys not sorted in dump:\n%s", d1)
	}
	if strings.Index(d1, `"a"=`) > strings.Index(d1, `"b"=`) {
		t.Fatalf("values not sorted in dump:\n%s", d1)
	}
	// the two [Zeta] sections merge
	if z := reg.Keys["Zeta"]; len(z.Values) != 3 {
		t.Fatalf("duplicate key sections did not merge: %d values", len(z.Values))
	}
	if strings.Contains(d1, "1700000000") {
		t.Fatalf("dump kept a timestamp:\n%s", d1)
	}

	parsed, err := registry.Parse(strings.NewReader(d1))
	if err != nil {
		t.Fatalf("reparse: %v", err)
	}
	if d2 := parsed.Dump(); d2 != d1 {
		t.Fatalf("dump not idempotent:\n--- first ---\n%s\n--- second ---\n%s", d1, d2)
	}
}

func TestDumpWrapsLongHex(t *testing.T) {
	reg := registry.New()
	reg.Arch = "win64"
	data := make([]byte, 100)
	for i := range data {
		data[i] = byte(i)
	}
	reg.Key(`Software\Blob`).Values["Big"] = registry.Value{Type: 3, Data: data}

	dumped := reg.Dump()
	if !strings.Contains(dumped, ",\\\n") {
		t.Fatalf("long hex value was not wrapped:\n%s", dumped)
	}
	back, err := registry.Parse(strings.NewReader(dumped))
	if err != nil {
		t.Fatalf("reparse wrapped dump: %v", err)
	}
	got, ok := back.GetValue(`Software\Blob`, "Big")
	if !ok || !bytes.Equal(got.Data, data) {
		t.Fatalf("wrapped hex round-trip lost data")
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"value outside a key": `WINE REGISTRY Version 2
"orphan"=dword:00000001
`,
		"unterminated value name": `WINE REGISTRY Version 2
[K]
"noequals"
`,
		"unparsable value": `WINE REGISTRY Version 2
[K]
"v"=notatype:whatever
`,
		"bad hex byte": `WINE REGISTRY Version 2
[K]
"v"=hex:zz
`,
	}
	for name, in := range cases {
		if _, err := registry.Parse(strings.NewReader(in)); err == nil {
			t.Errorf("%s: expected an error, got none", name)
		}
	}
}

func TestParseEmptyHive(t *testing.T) {
	reg, err := registry.Parse(strings.NewReader("WINE REGISTRY Version 2\n"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(reg.Keys) != 0 {
		t.Fatalf("expected no keys, got %d", len(reg.Keys))
	}
	if reg.Arch != "" {
		t.Fatalf("expected empty arch, got %q", reg.Arch)
	}
}

func TestValueEqualAndClone(t *testing.T) {
	a := registry.Value{Type: 3, Data: []byte{1, 2, 3}}
	b := a.Clone()
	if !a.Equal(b) {
		t.Fatal("clone not equal")
	}
	b.Data[0] = 9
	if a.Data[0] != 1 {
		t.Fatal("clone shares the backing array with the original")
	}
	if a.Equal(registry.Value{Type: 4, Data: []byte{1, 2, 3}}) {
		t.Fatal("values of different type compared equal")
	}
}

func keysOf(reg *registry.Reg) []string {
	out := make([]string, 0, len(reg.Keys))
	for k := range reg.Keys {
		out = append(out, k)
	}
	return out
}
