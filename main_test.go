package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func intercept(t *testing.T, f transport) {
	t.Helper()
	old := client.Transport
	client.Transport = f
	t.Cleanup(func() {
		client.Transport = old
		clear(cache.entries)
	})
}

func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func invoke(t *testing.T, method string, data any) (any, *pluginabi.Error) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return dispatch(method, raw)
}

func TestCredentialIsolation(t *testing.T) {
	const id = "example/new:free"
	const catalogJSON = `{"data":[
		{"id":"example/new:free","context_length":8192,"endpoints":["/api/v1/decisions"],"architecture":{"input_modalities":["text"],"output_modalities":["decisions"]}},
		{"id":"example/chat","endpoints":["/api/v1/decisions"],"architecture":{"output_modalities":["text"]}},
		{"id":"example/extract","endpoints":["/api/alpha/extractions"],"architecture":{"output_modalities":["decisions"]}}
	]}`
	intercept(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != origin+"/models/user?output_modalities=decisions" || r.Method != "GET" {
			t.Fatalf("unauthorized upstream request: %s %s", r.Method, r.URL)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer first":
			return response(200, catalogJSON), nil
		case "Bearer second":
			return response(200, `{"data":[]}`), nil
		default:
			t.Fatal("unexpected key")
			return nil, nil
		}
	})
	meta := map[string]any{"api_key": "first", "models": []string{id, id, "example/chat", "example/extract", "example/new"}}
	discover := func() []pluginapi.ModelInfo {
		v, err := invoke(t, pluginabi.MethodModelForAuth, pluginapi.AuthModelRequest{AuthProvider: provider, Metadata: meta})
		if err != nil {
			t.Fatal(err)
		}
		return v.(pluginapi.ModelResponse).Models
	}
	models := discover()
	if len(models) != 1 || models[0].ID != id || !models[0].SupportsDecisions || models[0].ContextLength != 8192 {
		t.Fatalf("incorrect models: %+v", models)
	}
	meta["api_key"] = "second"
	if len(discover()) != 0 {
		t.Fatal("catalog leaked across credentials")
	}
	req := pluginapi.ExecutorRequest{AuthProvider: provider, Model: id, SourceFormat: "openai-decisions", AuthMetadata: meta}
	for _, key := range []string{"second", "first"} {
		meta["api_key"] = key
		if key == "first" {
			meta["models"] = []string{"example/new"}
		}
		if _, err := invoke(t, pluginabi.MethodExecutorExecute, req); err == nil || err.HTTPStatus != 403 || err.Code != pluginabi.ErrorCodeModelNotFound {
			t.Fatalf("model outside catalog or local list: %v", err)
		}
	}
	delete(meta, "models")
	if len(discover()) != 0 {
		t.Fatal("missing list must not authorize any model")
	}
}

func TestDiscoveryTransientFailure(t *testing.T) {
	calls := 0
	intercept(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(503, ""), nil
		}
		return response(200, `{"data":[{"id":"new/model","endpoints":["/api/v1/decisions"],"architecture":{"output_modalities":["decisions"]}}]}`), nil
	})
	models, err := (account{key: "temporary", base: origin}).catalog()
	if err != nil || !models["new/model"].SupportsDecisions {
		t.Fatal("failed to register after temporary catalog outage", err)
	}
}

func TestDecisionsTransport(t *testing.T) {
	const id = "example/decision:free"
	status := 200
	intercept(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer upstream" || r.Header.Get("X-Private") != "" {
			t.Fatal("incorrect credentials or client header leak")
		}
		if r.Method == "GET" {
			return response(200, `{"data":[{"id":"example/decision:free","endpoints":["/api/v1/decisions"],"architecture":{"input_modalities":["text"],"output_modalities":["decisions"]}}]}`), nil
		}
		var body map[string]any
		if r.URL.String() != origin+"/decisions" || json.NewDecoder(r.Body).Decode(&body) != nil || body["state"] != "red" || body["model"] != id || body["models"] != nil || body["provider"].(map[string]any)["allow_fallbacks"] != false {
			t.Fatalf("unexpected upstream request: %v", body)
		}
		if status != 200 {
			res := response(status, `{"error":"private upstream detail"}`)
			res.Header.Set("Retry-After", "7")
			res.Header.Set("Location", "https://invalid.example/")
			return res, nil
		}
		return response(200, `{"answers":{"color":{"type":"noul","noul":0.9}},"usage":{"input_tokens":12}}`), nil
	})
	req := pluginapi.ExecutorRequest{AuthProvider: provider, Model: id, SourceFormat: "openai-decisions",
		Headers:     http.Header{"Authorization": {"Bearer client"}, "X-Private": {"yes"}},
		StorageJSON: []byte(`{"api_key":"upstream","models":["example/decision:free"]}`),
		Payload:     []byte(`{"model":"example/decision:free","input":"red","questions":[{"type":"predicate","name":"color","instructions":"Red?"}],"provider":{"allow_fallbacks":true},"models":["paid"]}`),
	}
	v, err := invoke(t, pluginabi.MethodExecutorExecute, req)
	if err != nil {
		t.Fatal(err)
	}
	body := string(v.(pluginapi.ExecutorResponse).Payload)
	if !strings.Contains(body, `"probability":0.9`) || !strings.Contains(body, `"input_tokens":12`) {
		t.Fatal(body)
	}
	for _, status = range []int{302, 400, 401, 402, 403, 422, 429, 503} {
		_, fail := invoke(t, pluginabi.MethodExecutorExecute, req)
		want := status
		if status == 302 {
			want = 502
		}
		scoped := status == 302 || status == 400 || status == 403 || status == 422
		if fail == nil || fail.HTTPStatus != want || fail.RetryAfterSeconds != 7 || strings.Contains(fail.Message, "private") || (fail.Code == pluginabi.ErrorCodeRequestScoped) != scoped || (status == 429 && fail.Code != pluginabi.ErrorCodeTransientRateLimit) {
			t.Fatalf("unsafe upstream failure %d: %+v", status, fail)
		}
	}
}
