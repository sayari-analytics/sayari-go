package api

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEnumsParseEveryConstant: every enum constant round-trips through its
// New<Enum>FromString constructor, Ptr() points at a copy, and unknown values
// are rejected with an error that names the enum (fail loud, no silent
// default).
func TestEnumsParseEveryConstant(t *testing.T) {
	for _, ec := range enumCases {
		ec := ec
		t.Run(ec.name, func(t *testing.T) {
			require.NotEmpty(t, ec.consts, "enum %s has no constants", ec.name)
			seen := map[string]bool{}
			for _, c := range ec.consts {
				assert.False(t, seen[c], "duplicate constant value %q", c)
				seen[c] = true

				got, err := ec.parse(c)
				require.NoError(t, err, "constant %q must parse", c)
				assert.Equal(t, c, got)
				assert.Equal(t, c, ec.ptr(c))

				// And it survives JSON as a plain string.
				b, err := json.Marshal(c)
				require.NoError(t, err)
				assert.JSONEq(t, string(b), `"`+c+`"`)
			}

			got, err := ec.parse("definitely-not-a-valid-member")
			require.Error(t, err)
			assert.Equal(t, "", got)
			assert.Contains(t, err.Error(), "is not a valid")
			assert.Contains(t, err.Error(), ec.name)

			_, err = ec.parse("")
			assert.Error(t, err, "empty string is not a member of %s", ec.name)
		})
	}
}

func TestEnumPtrDoesNotAliasReceiver(t *testing.T) {
	a := CountQualifierEq
	p := a.Ptr()
	*p = CountQualifierGte
	assert.Equal(t, CountQualifierEq, a, "Ptr() must return a pointer to a copy")
}

func TestEnumParseIsCaseSensitive(t *testing.T) {
	_, err := NewCountQualifierFromString("EQ")
	assert.Error(t, err)
	v, err := NewCountQualifierFromString("gte")
	require.NoError(t, err)
	assert.Equal(t, CountQualifierGte, v)
}
