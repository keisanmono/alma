package jsonx

import (
	"strings"
	"testing"
)

// Canonical is a promise: true means Marshal(Parse(s)) is s.
func checkCanonical(t *testing.T, s string) bool {
	t.Helper()
	ok := Canonical(s)
	if !ok {
		return false
	}
	v, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Canonical(%q) but Parse fails: %v", s, err)
	}
	if got := MarshalString(v); got != s {
		t.Fatalf("Canonical(%q) but Marshal(Parse) = %q", s, got)
	}
	return true
}

func TestCanonical(t *testing.T) {
	yes := []string{
		`{}`, `[]`, `null`, `true`, `0`, `-1`, `1.5`, `0.1`, `1e+21`, `123456789012345`, `1234567890123456`,
		`"a"`, `"é😀"`, `"\"\\\b\f\n\r\t"`, `"\u0000\u001f\u000b"`, "\" \"", `"x"`,
		`{"0":1,"2":2,"a":3,"b":[1,{"c":null}]}`,
		`{"id":"m1","role":"user","parts":[{"type":"text","text":"hi\nthere"}]}`,
		`{"__proto__":1}`, `{"4294967294":2,"a":1}`,
	}
	for _, s := range yes {
		if !checkCanonical(t, s) {
			t.Errorf("Canonical(%q) = false", s)
		}
	}
	no := []string{
		``, ` {}`, `{} `, `{ }`, `[1, 2]`, `{"a" :1}`, `-0`, `01`, `1.50`, `1E5`, `1e5`, `100e-2`, `0.0`,
		`"\/"`, "\"\\u00e9\"", `"\u0008"`, `"\u000A"`, `"\ud800"`, "\"\xff\"", "\"a\x01\"",
		`{"a":1,"a":2}`, `{"b":1,"0":2}`, `{"1":1,"0":2}`, `{"1":1,"1":2}`,
		`{"a":1`, `[1,]`, `tru`, `nul`, `"abc`, `{"a":1}x`, `12345678901234567890`,
	}
	for _, s := range no {
		if checkCanonical(t, s) {
			t.Errorf("Canonical(%q) = true", s)
		}
	}
	// A key that only looks like an index is an ordinary key.
	for _, s := range []string{`{"a":1,"01":2}`, `{"a":1,"4294967295":2}`, `{"a":1,"-1":2}`} {
		if !checkCanonical(t, s) {
			t.Errorf("Canonical(%q) = false", s)
		}
	}
	big := `{` + ""
	for i := 0; i < canonMaxKeys+1; i++ {
		if i > 0 {
			big += ","
		}
		big += `"k` + strings.Repeat("x", i) + `":1`
	}
	big += `}`
	if Canonical(big) {
		t.Error("an object past canonMaxKeys is left to Parse")
	}
	if !checkCanonical(t, `{"o":{"a":1},"p":2}`) {
		t.Error("nested")
	}
}

func TestRawField(t *testing.T) {
	r := Raw(`{"a":{"x":[1,"}"]},"isCron":true,"s":"a,b}","n":null,"z":[]}`)
	for k, want := range map[string]string{"a": `{"x":[1,"}"]}`, "isCron": "true", "s": `"a,b}"`, "n": "null", "z": "[]"} {
		v, ok := RawField(r, k)
		if !ok || MarshalString(v) != want {
			t.Errorf("RawField(%q) = %v %v, want %s", k, MarshalString(v), ok, want)
		}
	}
	if _, ok := RawField(r, "missing"); ok {
		t.Error("missing")
	}
	// Only a nested key or a string value has the name: still not a field.
	nested := Raw(`{"a":{"teamChannel":1},"b":"\"teamChannel\":","c":["teamChannel"]}`)
	if _, ok := RawField(nested, "teamChannel"); ok {
		t.Error("nested teamChannel")
	}
	if v, ok := RawField(Raw(`{"a":{"isCron":false},"isCron":true}`), "isCron"); !ok || v != true {
		t.Error("top-level isCron after a nested one", v, ok)
	}
	for _, s := range []string{`{}`, `[]`, `null`, `"x"`} {
		if _, ok := RawField(Raw(s), "a"); ok {
			t.Errorf("RawField(%s)", s)
		}
	}
	if MarshalString([]any{Raw(`{"a":1}`), "b"}) != `[{"a":1},"b"]` {
		t.Error("Marshal(Raw)")
	}
}

func TestRawForEachObjectAndArray(t *testing.T) {
	r := Raw(`{"a":{"x":[1,"}\""]},"b":"c,d]","n":null,"z":[]}`)
	var keys, vals []string
	if !RawForEachObject(r, func(k string, v Raw) bool {
		keys = append(keys, k)
		vals = append(vals, string(v))
		return true
	}) {
		t.Fatal("RawForEachObject returned false")
	}
	wantKeys := []string{`"a"`, `"b"`, `"n"`, `"z"`}
	wantVals := []string{`{"x":[1,"}\""]}`, `"c,d]"`, `null`, `[]`}
	if strings.Join(keys, "|") != strings.Join(wantKeys, "|") || strings.Join(vals, "|") != strings.Join(wantVals, "|") {
		t.Fatalf("got keys=%v vals=%v", keys, vals)
	}

	// Early stop.
	seen := 0
	if !RawForEachObject(r, func(k string, _ Raw) bool {
		seen++
		return k != `"b"`
	}) || seen != 2 {
		t.Fatalf("early stop object: seen=%d", seen)
	}

	// Empty object and non-objects.
	if !RawForEachObject(Raw(`{}`), func(string, Raw) bool { t.Fatal("empty called fn"); return true }) {
		t.Fatal("empty object returned false")
	}
	for _, bad := range []string{`[]`, `null`, `"x"`, `123`, ``, `{`} {
		if RawForEachObject(Raw(bad), func(string, Raw) bool { return true }) {
			t.Errorf("RawForEachObject(%q) = true, want false", bad)
		}
	}

	// Array iteration.
	arr := Raw(`[1,"a,b]",{"k":[2,3]},null,true]`)
	var elems []string
	if !RawForEachArray(arr, func(e Raw) bool {
		elems = append(elems, string(e))
		return true
	}) {
		t.Fatal("RawForEachArray returned false")
	}
	wantElems := []string{`1`, `"a,b]"`, `{"k":[2,3]}`, `null`, `true`}
	if strings.Join(elems, "|") != strings.Join(wantElems, "|") {
		t.Fatalf("got elems=%v", elems)
	}

	// Early stop array.
	seen = 0
	if !RawForEachArray(arr, func(e Raw) bool {
		seen++
		return e != `"a,b]"`
	}) || seen != 2 {
		t.Fatalf("early stop array: seen=%d", seen)
	}

	// Empty array and non-arrays.
	if !RawForEachArray(Raw(`[]`), func(Raw) bool { t.Fatal("empty called fn"); return true }) {
		t.Fatal("empty array returned false")
	}
	for _, bad := range []string{`{}`, `null`, `"x"`, `123`, ``, `[`} {
		if RawForEachArray(Raw(bad), func(Raw) bool { return true }) {
			t.Errorf("RawForEachArray(%q) = true, want false", bad)
		}
	}
}

func FuzzCanonical(f *testing.F) {
	for _, s := range []string{`{"a":[1,2.5,"x\n"],"0":null}`, `"\u001f"`, `[{"b":1,"a":2}]`, `1e21`, `-1.5e-7`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		checkCanonical(t, s)
		// Whatever Parse accepts, its Marshal is canonical (a text this short
		// cannot hold an object past the key cap).
		if v, err := Parse([]byte(s)); err == nil {
			m := MarshalString(v)
			if !Canonical(m) && len(m) < 5*canonMaxKeys {
				t.Fatalf("Marshal output %q not canonical", m)
			}
		}
	})
}
