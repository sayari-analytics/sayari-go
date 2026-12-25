package sdk

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sayari-analytics/sayari-go/generated/go/core"
)

func TestReplayRefusedError_MessageAndUnwrap(t *testing.T) {
	err := &ReplayRefusedError{Method: http.MethodPost, Path: "/v1/project", PreviousStatus: http.StatusBadGateway}
	assert.Equal(t, "not retrying POST /v1/project: the previous attempt returned 502 and may already have been applied", err.Error())

	var apiErr *core.APIError
	require.True(t, errors.As(err, &apiErr), "callers can still branch on the previous status")
	assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
}

func TestLoadCSV_MalformedHeaderIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.csv")
	// A bare quote inside an unquoted field is a csv.ParseError, not EOF.
	require.NoError(t, os.WriteFile(path, []byte("na\"me,country\nacme,US\n"), 0o600))
	header, rows, err := loadCSV(context.Background(), path)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrMissingHeader)
	assert.Nil(t, header)
	assert.Nil(t, rows)
}

func TestLoadCSV_MissingFileAndEmptyFile(t *testing.T) {
	_, _, err := loadCSV(context.Background(), filepath.Join(t.TempDir(), "nope.csv"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	empty := filepath.Join(t.TempDir(), "empty.csv")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	_, _, err = loadCSV(context.Background(), empty)
	assert.ErrorIs(t, err, ErrMissingHeader)
}
