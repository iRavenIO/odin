package errs

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegister_TwiceSameCodePanics(t *testing.T) {
	Register("errs_test_code", 409, "A test.")
	require.Panics(t, func() { Register("errs_test_code", 409, "A test.") })
}

func TestNew_UnknownCodePanics(t *testing.T) {
	require.Panics(t, func() { New("no_such_code") })
}

func TestNew_LooksUpStatus(t *testing.T) {
	e := New("version_conflict", map[string]any{"version": 3})
	require.Equal(t, 409, e.Status)
	require.Equal(t, 3, e.Details["version"])
}

func TestIs_SeesThroughWrapping(t *testing.T) {
	err := fmt.Errorf("outer: %w", New("not_found"))
	require.True(t, Is(err, "not_found"))
	require.False(t, Is(err, "forbidden"))
	require.False(t, Is(nil, "not_found"))
}

func TestWrite_Shape(t *testing.T) {
	w := httptest.NewRecorder()
	Write(w, New("forbidden"), "rqs_1")
	require.Equal(t, 403, w.Code)
	require.JSONEq(t, `{"error":{"code":"forbidden","message":"The caller may not do this.","request_id":"rqs_1","details":{}}}`, w.Body.String())
}
