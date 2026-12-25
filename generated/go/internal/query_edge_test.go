package internal

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type upperEncoder struct{ v string }

func (u upperEncoder) EncodeQueryValues(key string, values *url.Values) error {
	values.Add(key, "enc-"+u.v)
	return nil
}

type failingEncoder struct{}

func (failingEncoder) EncodeQueryValues(string, *url.Values) error {
	return errors.New("encode failed")
}

// zeroer reports itself empty based on N alone, ignoring M.
type zeroer struct {
	N int `url:"n"`
	M int `url:"m"`
}

func (z zeroer) IsZero() bool { return z.N == 0 }

func TestQueryValues_InputShapes(t *testing.T) {
	v, err := QueryValues(nil)
	require.NoError(t, err)
	assert.Empty(t, v)

	var nilPtr *struct{ A string }
	v, err = QueryValues(nilPtr)
	require.NoError(t, err)
	assert.Empty(t, v)

	_, err = QueryValues("not a struct")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expects struct input")

	_, err = QueryValues([]string{"a"})
	assert.Error(t, err)
}

func TestQueryValues_FieldEncoding(t *testing.T) {
	id := uuid.MustParse("123e4567-e89b-12d3-a456-426614174000")
	ts := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	nilEncoder := (*upperEncoder)(nil)

	type nested struct {
		Value string `url:"value"`
	}
	type example struct {
		Unnamed  string `url:",omitempty"`
		Skipped  string `url:"-"`
		NoTag    string
		When     time.Time         `url:"when"`
		Day      time.Time         `url:"day" format:"date"`
		ID       uuid.UUID         `url:"id"`
		Blob     []byte            `url:"blob"`
		PtrID    *uuid.UUID        `url:"ptr_id"`
		NilTime  *time.Time        `url:"nil_time"`
		Enc      upperEncoder      `url:"enc"`
		EncPtr   *upperEncoder     `url:"enc_ptr"`
		Nested   nested            `url:"nested"`
		Structs  []*nested         `url:"structs"`
		Strings  []string          `url:"strings"`
		Map      map[string]string `url:"map"`
		unexport string
	}
	_ = nilEncoder

	got, err := QueryValues(&example{
		Unnamed: "x",
		Skipped: "never",
		NoTag:   "never",
		When:    ts,
		Day:     ts,
		ID:      id,
		Blob:    []byte("hi"),
		PtrID:   &id,
		Enc:     upperEncoder{"a"},
		EncPtr:  &upperEncoder{"b"},
		Nested:  nested{"n"},
		Structs: []*nested{{"s1"}, nil, {"s2"}},
		Strings: []string{"p", "q"},
		Map:     map[string]string{"k": "v"},
	})
	require.NoError(t, err)

	assert.Equal(t, "x", got.Get("Unnamed"), "empty tag name falls back to the field name")
	assert.False(t, got.Has("Skipped"))
	assert.False(t, got.Has("NoTag"))
	assert.Equal(t, "2024-02-03T04:05:06Z", got.Get("when"))
	assert.Equal(t, "2024-02-03", got.Get("day"))
	assert.Equal(t, id.String(), got.Get("id"))
	assert.Equal(t, "aGk=", got.Get("blob"))
	assert.Equal(t, id.String(), got.Get("ptr_id"))
	assert.Equal(t, "enc-a", got.Get("enc"))
	assert.Equal(t, "enc-b", got.Get("enc_ptr"))
	assert.Equal(t, "n", got.Get("nested[value]"))
	assert.Equal(t, []string{"s1", "s2"}, got["structs[value]"])
	assert.Equal(t, []string{"p", "q"}, got["strings"])
	assert.Equal(t, "v", got.Get("map[k]"))
	assert.Equal(t, "", got.Get("nil_time"), "a nil pointer renders an empty value")
}

func TestQueryValues_NilPointerEncoderUsesZeroValue(t *testing.T) {
	type example struct {
		Enc *upperEncoder `url:"enc"`
	}
	got, err := QueryValues(&example{})
	require.NoError(t, err)
	assert.Equal(t, "enc-", got.Get("enc"))
}

func TestQueryValues_EncoderErrorsPropagate(t *testing.T) {
	type example struct {
		Enc failingEncoder `url:"enc"`
	}
	_, err := QueryValues(&example{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "encode failed")

	type nested struct {
		Enc failingEncoder `url:"enc"`
	}
	type viaStruct struct {
		N nested `url:"n"`
	}
	_, err = QueryValues(&viaStruct{})
	assert.Error(t, err, "errors from nested structs propagate")

	type viaSlice struct {
		N []*nested `url:"n"`
	}
	_, err = QueryValues(&viaSlice{N: []*nested{{}}})
	assert.Error(t, err, "errors from struct-pointer slice elements propagate")

	type viaMap struct {
		M map[string]nested `url:"m"`
	}
	_, err = QueryValues(&viaMap{M: map[string]nested{"k": {}}})
	assert.Error(t, err, "errors from map struct values propagate")

	type viaMapSlice struct {
		M map[string][]*nested `url:"m"`
	}
	_, err = QueryValues(&viaMapSlice{M: map[string][]*nested{"k": {{}}}})
	assert.Error(t, err, "errors from map slice elements propagate")
}

func TestQueryValues_Maps(t *testing.T) {
	type leaf struct {
		A string `url:"a"`
	}
	type example struct {
		Nil       map[string]string              `url:"nil"`
		Deep      map[string]map[string]int      `url:"deep"`
		Structs   map[string]leaf                `url:"structs"`
		Ptrs      map[string]*string             `url:"ptrs"`
		Iface     map[string]interface{}         `url:"iface"`
		Slices    map[string][]string            `url:"slices"`
		SlicePtrs map[string][]*leaf             `url:"sliceptrs"`
		EmptyList map[string][]string            `url:"emptylist"`
		Nested    map[string]map[string][]string `url:"nested"`
	}
	s := "ptr"
	got, err := QueryValues(&example{
		Deep:      map[string]map[string]int{"o": {"i": 3}},
		Structs:   map[string]leaf{"k": {A: "sa"}},
		Ptrs:      map[string]*string{"p": &s, "nil": nil},
		Iface:     map[string]interface{}{"x": "ix", "m": map[string]string{"y": "iy"}},
		Slices:    map[string][]string{"l": {"1", "2"}},
		SlicePtrs: map[string][]*leaf{"l": {{A: "z"}}},
		EmptyList: map[string][]string{"e": nil},
		Nested:    map[string]map[string][]string{"o": {"i": {"v"}}},
	})
	require.NoError(t, err)
	assert.False(t, got.Has("nil"))
	assert.Equal(t, "3", got.Get("deep[o][i]"))
	assert.Equal(t, "sa", got.Get("structs[k][a]"))
	assert.Equal(t, "ptr", got.Get("ptrs[p]"))
	assert.Equal(t, "ix", got.Get("iface[x]"))
	assert.Equal(t, "iy", got.Get("iface[m][y]"))
	assert.Equal(t, []string{"1", "2"}, got["slices[l]"])
	assert.Equal(t, "z", got.Get("sliceptrs[l][a]"))
	assert.False(t, got.Has("emptylist[e]"))
	assert.Equal(t, "v", got.Get("nested[o][i]"))
}

func TestQueryValues_OmitEmpty(t *testing.T) {
	type example struct {
		Bool   bool              `url:"bool,omitempty"`
		Int    int               `url:"int,omitempty"`
		Uint   uint              `url:"uint,omitempty"`
		Float  float64           `url:"float,omitempty"`
		Str    string            `url:"str,omitempty"`
		Slice  []string          `url:"slice,omitempty"`
		Map    map[string]string `url:"map,omitempty"`
		Ptr    *int              `url:"ptr,omitempty"`
		Iface  interface{}       `url:"iface,omitempty"`
		Struct struct {
			A int `url:"A"`
		} `url:"struct,omitempty"`
		Zero  zeroer `url:"zero,omitempty"`
		Array [0]int `url:"array,omitempty"`
	}
	got, err := QueryValues(&example{})
	require.NoError(t, err)
	// DOCUMENTED QUIRK: omitempty never omits a zero-valued struct, even one
	// that implements IsZero (isEmptyValue only consults IsZero for values that
	// reflect considers non-zero). This is why optional struct/time fields in
	// generated requests are pointers.
	assert.Equal(t, "struct%5BA%5D=0&zero%5Bm%5D=0&zero%5Bn%5D=0", got.Encode())

	// A value that is non-zero to reflection but reports IsZero() is omitted.
	got, err = QueryValues(&example{Zero: zeroer{M: 1}})
	require.NoError(t, err)
	assert.False(t, got.Has("zero[m]"))
	assert.False(t, got.Has("zero[n]"))

	one := 1
	got, err = QueryValues(&example{Bool: true, Int: 1, Uint: 2, Float: 1.5, Str: "s", Slice: []string{"a"}, Map: map[string]string{"k": "v"}, Ptr: &one, Iface: "i", Zero: zeroer{N: 4}})
	require.NoError(t, err)
	for _, k := range []string{"bool", "int", "uint", "float", "str", "slice", "map[k]", "ptr", "iface", "zero[n]"} {
		assert.True(t, got.Has(k), "%s should be present when non-empty", k)
	}
	assert.Equal(t, "true", got.Get("bool"))
	assert.Equal(t, "1.5", got.Get("float"))
}

func TestParseTagOptions(t *testing.T) {
	name, opts := parseTag("a,omitempty,other")
	assert.Equal(t, "a", name)
	assert.True(t, opts.Contains("omitempty"))
	assert.True(t, opts.Contains("other"))
	assert.False(t, opts.Contains("missing"))
	name, opts = parseTag("")
	assert.Equal(t, "", name)
	assert.False(t, opts.Contains("omitempty"))
}
