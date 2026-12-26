package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file exercises every generated Fern model (modelTypes, see
// registry_test.go) through reflection: populate each field with a distinct
// non-zero value, then assert the JSON wire contract, the decoder, the
// nil-safe getters, extra-property capture, String() and type-mismatch
// rejection. Hand-written tests for unions/enums/special types live in
// unions_test.go and enums_test.go.

// unionValues supplies a valid value for each union type. A union's zero value
// cannot be marshalled (the generated MarshalJSON fails loudly), so the
// reflection filler needs a real one wherever a model embeds a union.
var unionValues = map[reflect.Type]reflect.Value{
	reflect.TypeOf(BothIdentifierTypes{}):     reflect.ValueOf(NewBothIdentifierTypesFromIdentifierType("uscc")).Elem(),
	reflect.TypeOf(OntologyEntityTypeField{}): reflect.ValueOf(NewOntologyEntityTypeFieldFromAttributes("name")).Elem(),
	reflect.TypeOf(StringOrNumber{}):          reflect.ValueOf(NewStringOrNumberFromString("abc")).Elem(),
	reflect.TypeOf(TierCountKeys{}):           reflect.ValueOf(NewTierCountKeysWithTotalCountStringLiteral()).Elem(),
	reflect.TypeOf(RiskFactor{}):              reflect.ValueOf(NewRiskFactorWithAnyStringLiteral()).Elem(),
	reflect.TypeOf(RiskValue{}):               reflect.ValueOf(NewRiskValueFromString("high")).Elem(),
	reflect.TypeOf(TraversalRiskCategory{}):   reflect.ValueOf(NewTraversalRiskCategoryFromString("custom")).Elem(),
}

type filler struct {
	n    int
	path map[reflect.Type]bool // struct types currently being filled (cycle guard)
}

// fill returns a populated value of type t. Every scalar gets a distinct
// non-zero value so that field mix-ups (wrong JSON tag, swapped getter) show
// up as inequality rather than coincidentally equal zero values.
func (f *filler) fill(t reflect.Type, depth int) reflect.Value {
	f.n++
	if u, ok := unionValues[t]; ok {
		return u
	}
	v := reflect.New(t).Elem()
	switch t {
	case reflect.TypeOf(time.Time{}):
		// Date-only precision survives both RFC3339 and the SDK's Date type.
		v.Set(reflect.ValueOf(time.Date(2024, 1, 1+f.n%27, 0, 0, 0, 0, time.UTC)))
		return v
	case reflect.TypeOf(json.RawMessage{}):
		v.Set(reflect.ValueOf(json.RawMessage(`{"raw":true}`)))
		return v
	}
	switch t.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("s%d", f.n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(f.n))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(f.n))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(f.n) + 0.5)
	case reflect.Interface:
		v.Set(reflect.ValueOf(fmt.Sprintf("any%d", f.n)))
	case reflect.Ptr:
		if f.path[t.Elem()] {
			return v
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(f.fill(t.Elem(), depth+1))
		v.Set(p)
	case reflect.Slice:
		if f.path[t.Elem()] || (t.Elem().Kind() == reflect.Ptr && f.path[t.Elem().Elem()]) {
			return v
		}
		s := reflect.MakeSlice(t, 1, 1)
		s.Index(0).Set(f.fill(t.Elem(), depth+1))
		v.Set(s)
	case reflect.Map:
		// encoding/json can only encode string/integer/TextMarshaler keys. The
		// generated TierCount map is keyed by *TierCountKeys and therefore
		// cannot be encoded at all; see TestTierCountMapCannotBeDecoded.
		if k := t.Key(); k.Kind() != reflect.String && k.Kind() != reflect.Int {
			return v
		}
		m := reflect.MakeMap(t)
		m.SetMapIndex(f.fill(t.Key(), depth+1), f.fill(t.Elem(), depth+1))
		v.Set(m)
	case reflect.Struct:
		if f.path == nil {
			f.path = map[reflect.Type]bool{}
		}
		f.path[t] = true
		defer delete(f.path, t)
		for i := 0; i < t.NumField(); i++ {
			if t.Field(i).PkgPath != "" { // unexported
				continue
			}
			v.Field(i).Set(f.fill(t.Field(i).Type, depth+1))
		}
	}
	return v
}

func jsonName(sf reflect.StructField) (string, bool) {
	tag := sf.Tag.Get("json")
	if tag == "-" || sf.PkgPath != "" {
		return "", false
	}
	name := strings.Split(tag, ",")[0]
	if name == "" {
		name = sf.Name
	}
	return name, true
}

func typeName(t reflect.Type) string { return t.Name() }

// declaredModels parses the package's non-test sources and returns every struct
// type carrying the Fern `extraProperties` field (i.e. every response model).
func declaredModels(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	require.NoError(t, err)
	var names []string
	for _, f := range pkgs["api"].Files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range gd.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok || ts.Assign.IsValid() {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, fl := range st.Fields.List {
					for _, n := range fl.Names {
						if n.Name == "extraProperties" {
							names = append(names, ts.Name.Name)
						}
					}
				}
			}
		}
	}
	sort.Strings(names)
	return names
}

func TestRegistryMatchesDeclaredModels(t *testing.T) {
	var registered []string
	for _, mt := range modelTypes {
		registered = append(registered, mt.Name())
	}
	assert.Equal(t, declaredModels(t), registered,
		"registry_test.go is stale; regenerate it so new/removed Fern models are covered")
}

func TestRegistryCoversEveryModel(t *testing.T) {
	// The registry is generated from the package source; a stale registry
	// (after a Fern regeneration) must fail loudly rather than silently lose
	// coverage.
	assert.GreaterOrEqual(t, len(modelTypes), 300)
	assert.GreaterOrEqual(t, len(enumCases), 50)
	seen := map[string]bool{}
	for _, mt := range modelTypes {
		assert.False(t, seen[mt.Name()], "duplicate model %s", mt.Name())
		seen[mt.Name()] = true
		_, ok := reflect.PtrTo(mt).MethodByName("UnmarshalJSON")
		assert.True(t, ok, "%s must implement json.Unmarshaler", mt.Name())
		_, ok = reflect.PtrTo(mt).MethodByName("GetExtraProperties")
		assert.True(t, ok, "%s must expose GetExtraProperties", mt.Name())
	}
}

// marshalModel encodes a populated model. Models that embed the generated
// TierCountAgg (a map keyed by *TierCountKeys, see
// TestTierCountMapCannotBeDecoded) cannot be encoded by encoding/json before Go
// 1.27 (it fails with *json.UnsupportedTypeError even for an empty value),
// whereas Go 1.27+ encodes them. This is a version-dependent property of the
// generated defect, so the invariant asserted on every toolchain is: either the
// model encodes, or it fails with an UnsupportedTypeError naming TierCountKeys
// and still decodes the empty object. In the latter case ok is false and the
// caller skips the wire-level checks that need an encoded payload.
func marshalModel(t *testing.T, mt reflect.Type, v interface{}) (wire []byte, ok bool) {
	t.Helper()
	wire, err := json.Marshal(v)
	if err == nil {
		return wire, true
	}
	var unsupported *json.UnsupportedTypeError
	require.ErrorAs(t, err, &unsupported, "only the documented pointer-keyed map defect may prevent encoding")
	assert.Contains(t, err.Error(), "TierCountKeys")
	assert.NoError(t, json.Unmarshal([]byte(`{}`), reflect.New(mt).Interface()))
	t.Logf("%s is not encodable on this Go toolchain (known TierCount defect): %v", mt.Name(), err)
	return nil, false
}

// TestModelsWireRoundTrip: marshal a fully populated model, decode it with the
// generated UnmarshalJSON, re-encode, and require byte-identical JSON. Also
// require that every JSON-tagged field is present on the wire under its tag.
func TestModelsWireRoundTrip(t *testing.T) {
	for _, mt := range modelTypes {
		mt := mt
		t.Run(typeName(mt), func(t *testing.T) {
			f := &filler{}
			filled := reflect.New(mt)
			filled.Elem().Set(f.fill(mt, 0))

			wire, ok := marshalModel(t, mt, filled.Interface())
			if !ok {
				return
			}

			var obj map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(wire, &obj), "model must marshal to a JSON object: %s", wire)
			for i := 0; i < mt.NumField(); i++ {
				if name, ok := jsonName(mt.Field(i)); ok {
					assert.Contains(t, obj, name, "field %s missing from wire JSON", mt.Field(i).Name)
				}
			}

			decoded := reflect.New(mt)
			require.NoError(t, json.Unmarshal(wire, decoded.Interface()))
			again, err := json.Marshal(decoded.Interface())
			require.NoError(t, err)
			assert.JSONEq(t, string(wire), string(again))

			// A payload containing only known fields yields no extra properties.
			extras := decoded.MethodByName("GetExtraProperties").Call(nil)[0]
			assert.Zero(t, extras.Len(), "unexpected extra properties: %v", extras.Interface())
		})
	}
}

// TestModelsGetters checks every Get<Field> accessor returns exactly its field
// and is nil-receiver safe (the generated contract that lets callers chain
// getters through optional pointers).
func TestModelsGetters(t *testing.T) {
	for _, mt := range modelTypes {
		mt := mt
		t.Run(typeName(mt), func(t *testing.T) {
			f := &filler{}
			filled := reflect.New(mt)
			filled.Elem().Set(f.fill(mt, 0))
			nilRecv := reflect.Zero(reflect.PtrTo(mt))

			getters := 0
			for i := 0; i < mt.NumField(); i++ {
				sf := mt.Field(i)
				if sf.PkgPath != "" {
					continue
				}
				m := filled.MethodByName("Get" + sf.Name)
				if !m.IsValid() {
					continue
				}
				getters++
				got := m.Call(nil)[0].Interface()
				assert.Equal(t, filled.Elem().Field(i).Interface(), got, "Get%s", sf.Name)

				nilGot := nilRecv.MethodByName("Get" + sf.Name).Call(nil)[0]
				assert.True(t, nilGot.IsZero(), "Get%s on nil receiver must return the zero value, got %v", sf.Name, nilGot)
			}
			assert.Greater(t, getters, 0, "%s has no getters", mt.Name())
			// GetExtraProperties on a never-decoded model is nil, not a panic.
			assert.Nil(t, reflect.New(mt).MethodByName("GetExtraProperties").Call(nil)[0].Interface())
		})
	}
}

// TestModelsExtraPropertiesAndString: fields the API adds later must be kept
// (forward compatibility) and surfaced by String().
func TestModelsExtraPropertiesAndString(t *testing.T) {
	for _, mt := range modelTypes {
		mt := mt
		t.Run(typeName(mt), func(t *testing.T) {
			f := &filler{}
			filled := reflect.New(mt)
			filled.Elem().Set(f.fill(mt, 0))
			wire, ok := marshalModel(t, mt, filled.Interface())
			if !ok {
				return
			}

			var obj map[string]interface{}
			require.NoError(t, json.Unmarshal(wire, &obj))
			obj["zz_future_field"] = map[string]interface{}{"n": 1.0}
			withExtra, err := json.Marshal(obj)
			require.NoError(t, err)

			decoded := reflect.New(mt)
			require.NoError(t, json.Unmarshal(withExtra, decoded.Interface()))
			extras := decoded.MethodByName("GetExtraProperties").Call(nil)[0].Interface().(map[string]interface{})
			assert.Equal(t, map[string]interface{}{"zz_future_field": map[string]interface{}{"n": 1.0}}, extras)

			str := decoded.MethodByName("String").Call(nil)[0].String()
			assert.Contains(t, str, "zz_future_field", "String() must render the raw payload")
			assert.True(t, json.Valid([]byte(str)), "String() must be valid JSON: %s", str)

			// A model built in code (no raw payload) still stringifies to JSON.
			built := filled.MethodByName("String").Call(nil)[0].String()
			assert.True(t, json.Valid([]byte(built)), "String() of built value: %s", built)
		})
	}
}

// TestModelsRejectWrongTypes: a payload whose field has the wrong JSON type, or
// that is not an object at all, must fail to decode rather than silently
// produce a zero value.
func TestModelsRejectWrongTypes(t *testing.T) {
	for _, mt := range modelTypes {
		mt := mt
		t.Run(typeName(mt), func(t *testing.T) {
			for _, bad := range []string{`"a string"`, `[1,2]`, `12`, `true`} {
				assert.Error(t, json.Unmarshal([]byte(bad), reflect.New(mt).Interface()),
					"decoding %s into %s must fail", bad, mt.Name())
			}

			f := &filler{}
			filled := reflect.New(mt)
			filled.Elem().Set(f.fill(mt, 0))
			wire, ok := marshalModel(t, mt, filled.Interface())
			if !ok {
				return
			}
			var obj map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(wire, &obj))

			for i := 0; i < mt.NumField(); i++ {
				sf := mt.Field(i)
				name, ok := jsonName(sf)
				if !ok {
					continue
				}
				ft := sf.Type
				for ft.Kind() == reflect.Ptr {
					ft = ft.Elem()
				}
				var wrong string
				switch {
				case ft.Kind() == reflect.Interface, ft == reflect.TypeOf(json.RawMessage{}):
					continue // accepts anything
				case unionValues[ft].IsValid():
					continue // unions try several shapes
				case ft == reflect.TypeOf(time.Time{}):
					continue // custom date handling covered by the round trip
				case ft.Kind() == reflect.String:
					wrong = `{"not":"a string"}`
				default:
					wrong = `"not-the-right-type"`
				}
				mutated := map[string]json.RawMessage{}
				for k, v := range obj {
					mutated[k] = v
				}
				mutated[name] = json.RawMessage(wrong)
				body, err := json.Marshal(mutated)
				require.NoError(t, err)
				assert.Error(t, json.Unmarshal(body, reflect.New(mt).Interface()),
					"%s.%s accepted wrong-typed value %s", mt.Name(), sf.Name, wrong)
			}
		})
	}
}

func TestModelInventoryIsSortedAndStable(t *testing.T) {
	names := make([]string, 0, len(modelTypes))
	for _, mt := range modelTypes {
		names = append(names, mt.Name())
	}
	assert.True(t, sort.StringsAreSorted(names), "registry must stay sorted so regenerations diff cleanly")
}

// TestModelsStringFallsBackWhenUnencodable: String() is used in logs and error
// messages, so it must never panic or return "" when the value cannot be
// encoded as JSON. It degrades to Go-syntax output instead. A model built in
// code (no raw payload) with an unencodable value reaches that branch.
func TestModelsStringFallsBackWhenUnencodable(t *testing.T) {
	poisoned := 0
	for _, mt := range modelTypes {
		mt := mt
		for i := 0; i < mt.NumField(); i++ {
			sf := mt.Field(i)
			if sf.PkgPath != "" {
				continue
			}
			var poison reflect.Value
			switch {
			case sf.Type.Kind() == reflect.Interface:
				poison = reflect.ValueOf(make(chan int))
			case sf.Type.Kind() == reflect.Float64 && sf.Tag.Get("json") != "-":
				poison = reflect.ValueOf(math.NaN())
			case sf.Type == reflect.TypeOf((*float64)(nil)):
				poison = reflect.ValueOf(Float64(math.NaN()))
			case sf.Type == reflect.TypeOf([]float64(nil)):
				poison = reflect.ValueOf([]float64{math.NaN()})
			case sf.Type == reflect.TypeOf([]interface{}(nil)):
				poison = reflect.ValueOf([]interface{}{make(chan int)})
			case sf.Type == reflect.TypeOf(map[string]interface{}(nil)):
				poison = reflect.ValueOf(map[string]interface{}{"k": make(chan int)})
			default:
				continue
			}
			poisoned++
			t.Run(mt.Name()+"."+sf.Name, func(t *testing.T) {
				v := reflect.New(mt)
				v.Elem().Field(i).Set(poison)
				_, err := json.Marshal(v.Interface())
				require.Error(t, err, "precondition: value must be unencodable")
				var s string
				require.NotPanics(t, func() { s = v.MethodByName("String").Call(nil)[0].String() })
				assert.Contains(t, s, mt.Name(), "fallback should be Go-syntax output naming the type")
			})
			break // one poisoned field per model is enough
		}
	}
	assert.Greater(t, poisoned, 60, "expected the fallback to be exercised on many models")
}
