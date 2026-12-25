package internal

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDate(t *testing.T) {
	ts := time.Date(2024, 5, 6, 13, 14, 15, 0, time.UTC)

	d := NewDate(ts)
	assert.Equal(t, ts, d.Time())
	assert.Equal(t, &ts, d.TimePtr(), "TimePtr aliases the stored time")
	b, err := json.Marshal(d)
	require.NoError(t, err)
	assert.Equal(t, `"2024-05-06"`, string(b), "dates drop the time of day")

	assert.Nil(t, NewOptionalDate(nil))
	assert.Equal(t, ts, NewOptionalDate(&ts).Time())

	var nilDate *Date
	assert.True(t, nilDate.Time().IsZero())
	assert.Nil(t, nilDate.TimePtr())
	assert.Nil(t, (&Date{}).TimePtr())
	zero := time.Time{}
	assert.Nil(t, NewDate(zero).TimePtr(), "a zero time is reported as absent")

	var got Date
	require.NoError(t, json.Unmarshal([]byte(`"2024-05-06"`), &got))
	assert.Equal(t, time.Date(2024, 5, 6, 0, 0, 0, 0, time.UTC), got.Time())

	assert.Error(t, json.Unmarshal([]byte(`"06/05/2024"`), &got))
	assert.Error(t, json.Unmarshal([]byte(`"2024-05-06T01:02:03Z"`), &got), "date-times are not dates")
	assert.Error(t, json.Unmarshal([]byte(`20240506`), &got))
}

// DOCUMENTED GENERATED-CODE QUIRK. MarshalJSON on a Date with no time returns
// (nil, nil); as a standalone value that is empty, invalid JSON, which
// encoding/json reports as an error. The generated models never hit this
// because they always build dates via NewDate, but the behaviour is locked.
func TestDateEmptyMarshalIsInvalidJSON(t *testing.T) {
	out, err := (*Date)(nil).MarshalJSON()
	assert.NoError(t, err)
	assert.Nil(t, out)

	_, err = json.Marshal(&Date{})
	assert.Error(t, err)
}

func TestDateTime(t *testing.T) {
	ts := time.Date(2024, 5, 6, 13, 14, 15, 0, time.UTC)

	d := NewDateTime(ts)
	assert.Equal(t, ts, d.Time())
	assert.Equal(t, &ts, d.TimePtr())
	b, err := json.Marshal(d)
	require.NoError(t, err)
	assert.Equal(t, `"2024-05-06T13:14:15Z"`, string(b))

	assert.Nil(t, NewOptionalDateTime(nil))
	assert.Equal(t, ts, NewOptionalDateTime(&ts).Time())

	var nilDT *DateTime
	assert.True(t, nilDT.Time().IsZero())
	assert.Nil(t, nilDT.TimePtr())
	assert.Nil(t, (&DateTime{}).TimePtr())
	assert.Nil(t, NewDateTime(time.Time{}).TimePtr())

	out, err := nilDT.MarshalJSON()
	assert.NoError(t, err)
	assert.Nil(t, out)

	var got DateTime
	require.NoError(t, json.Unmarshal([]byte(`"2024-05-06T13:14:15+02:00"`), &got))
	assert.True(t, got.Time().Equal(time.Date(2024, 5, 6, 11, 14, 15, 0, time.UTC)))

	assert.Error(t, json.Unmarshal([]byte(`"2024-05-06"`), &got), "a bare date is not an RFC3339 date-time")
	assert.Error(t, json.Unmarshal([]byte(`"nope"`), &got))
	assert.Error(t, json.Unmarshal([]byte(`12`), &got))
}
