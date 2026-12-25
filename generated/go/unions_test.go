package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each generated union tries its variants in declaration order on decode, and
// re-encodes whichever variant was selected. These tests pin that behaviour,
// including the loud failure for an empty union.

type unionCase struct {
	name string
	// decode parses wire into a fresh union, marshals it back and dispatches
	// it through Accept, returning the re-encoded JSON and a "Variant:value"
	// tag from the visitor.
	run func(wire string) (reencoded string, visited string, err error)
}

type riskValueVisitor struct{ got string }

func (v *riskValueVisitor) VisitString(s string) error { v.got = "String:" + s; return nil }
func (v *riskValueVisitor) VisitDouble(f float64) error {
	v.got = fmt.Sprintf("Double:%v", f)
	return nil
}
func (v *riskValueVisitor) VisitBoolean(b bool) error {
	v.got = fmt.Sprintf("Boolean:%v", b)
	return nil
}

type stringOrNumberVisitor struct{ got string }

func (v *stringOrNumberVisitor) VisitString(s string) error { v.got = "String:" + s; return nil }
func (v *stringOrNumberVisitor) VisitInteger(i int) error {
	v.got = fmt.Sprintf("Integer:%d", i)
	return nil
}
func (v *stringOrNumberVisitor) VisitDouble(f float64) error {
	v.got = fmt.Sprintf("Double:%v", f)
	return nil
}

type tierCountKeysVisitor struct{ got string }

func (v *tierCountKeysVisitor) VisitUpstreamTiers(u UpstreamTiers) error {
	v.got = "UpstreamTiers:" + string(u)
	return nil
}
func (v *tierCountKeysVisitor) VisitTotalCountStringLiteral(s string) error {
	v.got = "TotalCount:" + s
	return nil
}

type riskFactorVisitor struct{ got string }

func (v *riskFactorVisitor) VisitRiskList(r []Risk) error {
	v.got = fmt.Sprintf("RiskList:%v", r)
	return nil
}
func (v *riskFactorVisitor) VisitAnyStringLiteral(s string) error { v.got = "Any:" + s; return nil }

type traversalRiskCategoryVisitor struct{ got string }

func (v *traversalRiskCategoryVisitor) VisitRiskCategoryList(r []RiskCategory) error {
	v.got = fmt.Sprintf("List:%v", r)
	return nil
}
func (v *traversalRiskCategoryVisitor) VisitString(s string) error { v.got = "String:" + s; return nil }

type bothIdentifierTypesVisitor struct{ got string }

func (v *bothIdentifierTypesVisitor) VisitIdentifierType(i IdentifierType) error {
	v.got = "Identifier:" + string(i)
	return nil
}
func (v *bothIdentifierTypesVisitor) VisitWeakIdentifierType(i WeakIdentifierType) error {
	v.got = "Weak:" + string(i)
	return nil
}

type ontologyEntityTypeFieldVisitor struct{ got string }

func (v *ontologyEntityTypeFieldVisitor) VisitAttributes(a Attributes) error {
	v.got = "Attributes:" + string(a)
	return nil
}
func (v *ontologyEntityTypeFieldVisitor) VisitRelationships(r Relationships) error {
	v.got = "Relationships:" + string(r)
	return nil
}

func roundTrip[U any, PU interface {
	*U
	json.Unmarshaler
}](wire string, accept func(PU) (string, error)) (string, string, error) {
	var u U
	if err := json.Unmarshal([]byte(wire), PU(&u)); err != nil {
		return "", "", err
	}
	out, err := json.Marshal(u)
	if err != nil {
		return "", "", err
	}
	visited, err := accept(PU(&u))
	return string(out), visited, err
}

func TestUnionDecodeEncodeAccept(t *testing.T) {
	tests := []struct {
		name    string
		wire    string
		run     func(string) (string, string, error)
		out     string
		visited string
		wantErr string
	}{
		// RiskValue: string | double | boolean
		{name: "RiskValue/string", wire: `"high"`, out: `"high"`, visited: "String:high", run: runRiskValue},
		{name: "RiskValue/number", wire: `2.5`, out: `2.5`, visited: "Double:2.5", run: runRiskValue},
		{name: "RiskValue/bool", wire: `true`, out: `true`, visited: "Boolean:true", run: runRiskValue},
		{name: "RiskValue/false is a real value", wire: `false`, out: `false`, visited: "Boolean:false", run: runRiskValue},
		{name: "RiskValue/object rejected", wire: `{"a":1}`, run: runRiskValue, wantErr: "cannot be deserialized as a *api.RiskValue"},

		// StringOrNumber: string | int | double (first match wins)
		{name: "StringOrNumber/string", wire: `"x"`, out: `"x"`, visited: "String:x", run: runStringOrNumber},
		{name: "StringOrNumber/integer", wire: `7`, out: `7`, visited: "Integer:7", run: runStringOrNumber},
		{name: "StringOrNumber/double", wire: `7.25`, out: `7.25`, visited: "Double:7.25", run: runStringOrNumber},
		{name: "StringOrNumber/whole-valued float falls to double", wire: `7.0`, out: `7`, visited: "Double:7", run: runStringOrNumber},
		{name: "StringOrNumber/bool rejected", wire: `true`, run: runStringOrNumber, wantErr: "cannot be deserialized"},

		// TierCountKeys: UpstreamTiers enum | literal "totalCount". UpstreamTiers
		// is an unvalidated string alias so it swallows every string, which makes
		// the literal variant unreachable from JSON; see TestUnionLiteralVariantUnreachableFromJSON.
		{name: "TierCountKeys/enum string", wire: `"tier1"`, out: `"tier1"`, visited: "UpstreamTiers:tier1", run: runTierCountKeys},
		{name: "TierCountKeys/number rejected", wire: `3`, run: runTierCountKeys, wantErr: "cannot be deserialized"},

		// RiskFactor: []Risk | literal "any"
		{name: "RiskFactor/any literal", wire: `"any"`, out: `"any"`, visited: "Any:any", run: runRiskFactor},
		{name: "RiskFactor/wrong literal rejected", wire: `"all"`, run: runRiskFactor, wantErr: `expected any got all`},
		{name: "RiskFactor/list", wire: `["sanctioned","pep"]`, out: `["sanctioned","pep"]`, visited: "RiskList:[sanctioned pep]", run: runRiskFactor},
		{name: "RiskFactor/number rejected", wire: `1`, run: runRiskFactor, wantErr: "cannot be deserialized"},

		// TraversalRiskCategory: []RiskCategory | string
		{name: "TraversalRiskCategory/list", wire: `["cat_a"]`, out: `["cat_a"]`, visited: "List:[cat_a]", run: runTraversalRiskCategory},
		{name: "TraversalRiskCategory/custom string", wire: `"my_category"`, out: `"my_category"`, visited: "String:my_category", run: runTraversalRiskCategory},
		{name: "TraversalRiskCategory/number rejected", wire: `4`, run: runTraversalRiskCategory, wantErr: "cannot be deserialized"},

		// BothIdentifierTypes / OntologyEntityTypeField: two string-alias variants.
		{name: "BothIdentifierTypes/string", wire: `"uscc"`, out: `"uscc"`, visited: "Identifier:uscc", run: runBothIdentifierTypes},
		{name: "BothIdentifierTypes/number rejected", wire: `1`, run: runBothIdentifierTypes, wantErr: "cannot be deserialized"},
		{name: "OntologyEntityTypeField/string", wire: `"name"`, out: `"name"`, visited: "Attributes:name", run: runOntologyEntityTypeField},
		{name: "OntologyEntityTypeField/number rejected", wire: `1`, run: runOntologyEntityTypeField, wantErr: "cannot be deserialized"},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			out, visited, err := tt.run(tt.wire)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.out, out)
			assert.Equal(t, tt.visited, visited)
		})
	}
}

func runRiskValue(w string) (string, string, error) {
	return roundTrip[RiskValue](w, func(u *RiskValue) (string, error) {
		v := &riskValueVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}
func runStringOrNumber(w string) (string, string, error) {
	return roundTrip[StringOrNumber](w, func(u *StringOrNumber) (string, error) {
		v := &stringOrNumberVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}
func runTierCountKeys(w string) (string, string, error) {
	return roundTrip[TierCountKeys](w, func(u *TierCountKeys) (string, error) {
		v := &tierCountKeysVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}
func runRiskFactor(w string) (string, string, error) {
	return roundTrip[RiskFactor](w, func(u *RiskFactor) (string, error) {
		v := &riskFactorVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}
func runTraversalRiskCategory(w string) (string, string, error) {
	return roundTrip[TraversalRiskCategory](w, func(u *TraversalRiskCategory) (string, error) {
		v := &traversalRiskCategoryVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}
func runBothIdentifierTypes(w string) (string, string, error) {
	return roundTrip[BothIdentifierTypes](w, func(u *BothIdentifierTypes) (string, error) {
		v := &bothIdentifierTypesVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}
func runOntologyEntityTypeField(w string) (string, string, error) {
	return roundTrip[OntologyEntityTypeField](w, func(u *OntologyEntityTypeField) (string, error) {
		v := &ontologyEntityTypeFieldVisitor{}
		err := u.Accept(v)
		return v.got, err
	})
}

// Constructors select the variant explicitly and must encode/visit as that
// variant even when its value would be a zero value that Accept's fallback
// checks cannot detect.
func TestUnionConstructors(t *testing.T) {
	t.Run("RiskValue", func(t *testing.T) {
		for _, tc := range []struct {
			u    *RiskValue
			json string
			get  string
		}{
			{NewRiskValueFromString(""), `""`, "String:"},
			{NewRiskValueFromDouble(0), `0`, "Double:0"},
			{NewRiskValueFromBoolean(false), `false`, "Boolean:false"},
		} {
			b, err := json.Marshal(tc.u)
			require.NoError(t, err)
			assert.Equal(t, tc.json, string(b))
			v := &riskValueVisitor{}
			require.NoError(t, tc.u.Accept(v))
			assert.Equal(t, tc.get, v.got)
		}
		u := NewRiskValueFromDouble(1.5)
		assert.Equal(t, 1.5, u.GetDouble())
		assert.Equal(t, "", u.GetString())
		assert.False(t, u.GetBoolean())
		var nilU *RiskValue
		assert.Equal(t, "", nilU.GetString())
		assert.Equal(t, 0.0, nilU.GetDouble())
		assert.False(t, nilU.GetBoolean())
	})
	t.Run("StringOrNumber", func(t *testing.T) {
		for _, tc := range []struct {
			u    *StringOrNumber
			json string
			get  string
		}{
			{NewStringOrNumberFromString(""), `""`, "String:"},
			{NewStringOrNumberFromInteger(0), `0`, "Integer:0"},
			{NewStringOrNumberFromDouble(0), `0`, "Double:0"},
		} {
			b, err := json.Marshal(tc.u)
			require.NoError(t, err)
			assert.Equal(t, tc.json, string(b))
			v := &stringOrNumberVisitor{}
			require.NoError(t, tc.u.Accept(v))
			assert.Equal(t, tc.get, v.got)
		}
		var nilU *StringOrNumber
		assert.Equal(t, "", nilU.GetString())
		assert.Equal(t, 0, nilU.GetInteger())
		assert.Equal(t, 0.0, nilU.GetDouble())
		assert.Equal(t, 3, NewStringOrNumberFromInteger(3).GetInteger())
	})
	t.Run("TierCountKeys", func(t *testing.T) {
		lit := NewTierCountKeysWithTotalCountStringLiteral()
		b, err := json.Marshal(lit)
		require.NoError(t, err)
		assert.Equal(t, `"totalCount"`, string(b))
		v := &tierCountKeysVisitor{}
		require.NoError(t, lit.Accept(v))
		assert.Equal(t, "TotalCount:totalCount", v.got)
		assert.Equal(t, "totalCount", lit.TotalCountStringLiteral)

		tier := NewTierCountKeysFromUpstreamTiers("tier2")
		b, err = json.Marshal(tier)
		require.NoError(t, err)
		assert.Equal(t, `"tier2"`, string(b))
		assert.Equal(t, UpstreamTiers("tier2"), tier.GetUpstreamTiers())
		var nilU *TierCountKeys
		assert.Equal(t, UpstreamTiers(""), nilU.GetUpstreamTiers())
		assert.Equal(t, "", "")
	})
	t.Run("RiskFactor", func(t *testing.T) {
		any := NewRiskFactorWithAnyStringLiteral()
		b, err := json.Marshal(any)
		require.NoError(t, err)
		assert.Equal(t, `"any"`, string(b))
		list := NewRiskFactorFromRiskList([]Risk{"sanctioned"})
		b, err = json.Marshal(list)
		require.NoError(t, err)
		assert.Equal(t, `["sanctioned"]`, string(b))
		assert.Equal(t, []Risk{"sanctioned"}, list.GetRiskList())
		assert.Equal(t, "any", any.AnyStringLiteral)
		var nilU *RiskFactor
		assert.Nil(t, nilU.GetRiskList())
		assert.Equal(t, "", "")
	})
	t.Run("TraversalRiskCategory", func(t *testing.T) {
		list := NewTraversalRiskCategoryFromRiskCategoryList([]RiskCategory{"a"})
		b, err := json.Marshal(list)
		require.NoError(t, err)
		assert.Equal(t, `["a"]`, string(b))
		str := NewTraversalRiskCategoryFromString("x")
		assert.Equal(t, "x", str.GetString())
		assert.Equal(t, []RiskCategory{"a"}, list.GetRiskCategoryList())
		var nilU *TraversalRiskCategory
		assert.Nil(t, nilU.GetRiskCategoryList())
		assert.Equal(t, "", nilU.GetString())
	})
	t.Run("BothIdentifierTypes", func(t *testing.T) {
		weak := NewBothIdentifierTypesFromWeakIdentifierType("phone")
		b, err := json.Marshal(weak)
		require.NoError(t, err)
		assert.Equal(t, `"phone"`, string(b))
		v := &bothIdentifierTypesVisitor{}
		require.NoError(t, weak.Accept(v))
		assert.Equal(t, "Weak:phone", v.got)
		assert.Equal(t, WeakIdentifierType("phone"), weak.GetWeakIdentifierType())
		id := NewBothIdentifierTypesFromIdentifierType("uscc")
		assert.Equal(t, IdentifierType("uscc"), id.GetIdentifierType())
		var nilU *BothIdentifierTypes
		assert.Equal(t, IdentifierType(""), nilU.GetIdentifierType())
		assert.Equal(t, WeakIdentifierType(""), nilU.GetWeakIdentifierType())
	})
	t.Run("OntologyEntityTypeField", func(t *testing.T) {
		rel := NewOntologyEntityTypeFieldFromRelationships("owner_of")
		b, err := json.Marshal(rel)
		require.NoError(t, err)
		assert.Equal(t, `"owner_of"`, string(b))
		v := &ontologyEntityTypeFieldVisitor{}
		require.NoError(t, rel.Accept(v))
		assert.Equal(t, "Relationships:owner_of", v.got)
		assert.Equal(t, Relationships("owner_of"), rel.GetRelationships())
		attr := NewOntologyEntityTypeFieldFromAttributes("name")
		assert.Equal(t, Attributes("name"), attr.GetAttributes())
		var nilU *OntologyEntityTypeField
		assert.Equal(t, Attributes(""), nilU.GetAttributes())
		assert.Equal(t, Relationships(""), nilU.GetRelationships())
	})
}

// An empty union has no variant to encode or visit; the generated code reports
// that as an error instead of emitting `null`.
func TestEmptyUnionsFailLoudly(t *testing.T) {
	_, err := json.Marshal(RiskValue{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not include a non-empty union type")
	assert.Error(t, (&RiskValue{}).Accept(&riskValueVisitor{}))

	_, err = json.Marshal(StringOrNumber{})
	require.Error(t, err)
	assert.Error(t, (&StringOrNumber{}).Accept(&stringOrNumberVisitor{}))

	_, err = json.Marshal(TierCountKeys{})
	require.Error(t, err)
	assert.Error(t, (&TierCountKeys{}).Accept(&tierCountKeysVisitor{}))

	_, err = json.Marshal(RiskFactor{})
	require.Error(t, err)
	assert.Error(t, (&RiskFactor{}).Accept(&riskFactorVisitor{}))

	_, err = json.Marshal(TraversalRiskCategory{})
	require.Error(t, err)
	assert.Error(t, (&TraversalRiskCategory{}).Accept(&traversalRiskCategoryVisitor{}))

	_, err = json.Marshal(BothIdentifierTypes{})
	require.Error(t, err)
	assert.Error(t, (&BothIdentifierTypes{}).Accept(&bothIdentifierTypesVisitor{}))

	_, err = json.Marshal(OntologyEntityTypeField{})
	require.Error(t, err)
	assert.Error(t, (&OntologyEntityTypeField{}).Accept(&ontologyEntityTypeFieldVisitor{}))
}

// A visitor error must be propagated unchanged.
func TestUnionAcceptPropagatesVisitorError(t *testing.T) {
	boom := errors.New("boom")
	err := NewRiskValueFromString("x").Accept(errVisitor{boom})
	assert.ErrorIs(t, err, boom)
}

type errVisitor struct{ err error }

func (e errVisitor) VisitString(string) error  { return e.err }
func (e errVisitor) VisitDouble(float64) error { return e.err }
func (e errVisitor) VisitBoolean(bool) error   { return e.err }

// DOCUMENTED GENERATED-CODE DEFECT (xfail style). Fern decodes a two-variant
// union by trying each variant in order, but string-alias enums accept any
// string, so for unions whose first variant is such an alias the second
// variant can never be selected from JSON. Here "totalCount" is a valid
// TierCountKeys literal on the wire, yet decodes as UpstreamTiers. When the
// generator is fixed this test will fail; flip the assertions then.
func TestUnionLiteralVariantUnreachableFromJSON(t *testing.T) {
	var k TierCountKeys
	require.NoError(t, json.Unmarshal([]byte(`"totalCount"`), &k))
	assert.Equal(t, UpstreamTiers("totalCount"), k.GetUpstreamTiers(), "known defect: decoded as the enum variant")
	assert.Equal(t, "", k.TotalCountStringLiteral, "known defect: literal variant is unreachable")

	var b BothIdentifierTypes
	require.NoError(t, json.Unmarshal([]byte(`"anything-weak"`), &b))
	assert.Equal(t, WeakIdentifierType(""), b.GetWeakIdentifierType(), "known defect: weak identifier variant is unreachable")
}

// DOCUMENTED GENERATED-CODE DEFECT (xfail style). TierCount is declared as
// map[*TierCountKeys]int; encoding/json can only use string, integer or
// encoding.TextMarshaler map keys, so any non-empty tier-count map in an API
// response (e.g. project entity aggregations) fails to decode and cannot be
// encoded. Locked here so a generator fix is noticed.
func TestTierCountMapCannotBeDecoded(t *testing.T) {
	var tc TierCount
	err := json.Unmarshal([]byte(`{"tier1":3}`), &tc)
	require.Error(t, err, "known defect: map keyed by a union pointer is not decodable")
	assert.Contains(t, err.Error(), "TierCountKeys")

	_, err = json.Marshal(TierCount{NewTierCountKeysFromUpstreamTiers("tier1"): 3})
	assert.Error(t, err, "known defect: map keyed by a union pointer is not encodable")

	// The empty object is the only payload that survives.
	var empty ProjectEntitiesAggs
	assert.NoError(t, json.Unmarshal([]byte(`{}`), &empty))
}
