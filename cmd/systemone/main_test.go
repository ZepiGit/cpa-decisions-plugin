package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdapterDelegatesAuthentication(t *testing.T) {
	const body = `{"model":"~typesafe/jev-latest","state":"hello","questions":{"q":{"type":"noul","instructions":"Greeting?"}}}`
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var data struct {
			Input     string
			Questions []struct{ Name string }
		}
		if r.URL.Path != "/v1/decisions" || r.Header.Get("Authorization") != "Bearer invalid" || r.Header.Get("Cookie") != "" || json.NewDecoder(r.Body).Decode(&data) != nil || data.Input != "hello" || len(data.Questions) != 1 || data.Questions[0].Name != "q" {
			t.Error("invalid CPA request or leaked headers")
		}
		w.WriteHeader(401)
	}))
	defer server.Close()
	h := adapter(server.URL+"/v1/decisions", []string{"~typesafe/jev-latest"})
	for _, tc := range []struct {
		body, auth string
		status     int
	}{{body, "", 401}, {body, "Bearer invalid", 401}, {strings.Replace(body, "~typesafe/jev-latest", "other/model", 1), "Bearer invalid", 400}} {
		r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(tc.body))
		r.Header.Set("Authorization", tc.auth)
		r.Header.Set("Cookie", "private")
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != tc.status {
			t.Fatalf("want %d, got %d", tc.status, w.Code)
		}
	}
	if calls != 1 {
		t.Fatalf("forwarded %d requests", calls)
	}
}
