package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ringsaturn/tzf"
)

func TestTimezoneHandler(t *testing.T) {
	var err error
	finder, err = tzf.NewDefaultFinder()
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/timezone?lat=47.37&lon=8.54", nil)
	w := httptest.NewRecorder()
	timezoneHandler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["timezone"] != "Europe/Zurich" {
		t.Fatalf("timezone = %q, want Europe/Zurich", got["timezone"])
	}
}

func TestLatlonRejectsGarbage(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/timezone?lat=abc&lon=8.54", nil)
	if _, _, err := latlon(req); err == nil {
		t.Fatal("expected error for non-numeric lat")
	}
	req = httptest.NewRequest(http.MethodGet, "/timezone?lat=200&lon=8.54", nil)
	if _, _, err := latlon(req); err == nil {
		t.Fatal("expected error for out-of-range lat")
	}
}
