package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestEndpointIsolation(t *testing.T) {
	intercept(t, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected request to %s", r.URL.Host)
		return nil, nil
	})
	for _, base := range []any{nil, "", "http://example.org/v1", "https://bad@host/v1", "https://host/v1?token=x", "https://host/v1#x", "https://decisionsapi.pro/api/v2", "https://openrouter.ai/api/v2"} {
		m := map[string]any{"api_key": "test", "models": []string{"test"}, "base_url": base}
		value, failure := invoke(t, pluginabi.MethodModelForAuth, pluginapi.AuthModelRequest{AuthProvider: provider, Metadata: m})
		if failure != nil || len(value.(pluginapi.ModelResponse).Models) != 0 {
			t.Fatalf("registered invalid endpoint %v", base)
		}
	}
	for _, meta := range []map[string]any{{"api_key": "sk_decisionsapi_fixture"}, {"api_key": "sk-or-fixture", "base_url": decisionsPro}} {
		if credential(meta, nil).key != "" {
			t.Fatal("credential bound to wrong service")
		}
	}
}

func TestProviderCatalogAndRouting(t *testing.T) {
	const id = "gpt-6-luna"
	requests := 0
	intercept(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("wrong key")
		}
		switch r.Method + " " + r.URL.String() {
		case "GET " + origin + "/models/user?output_modalities=decisions":
			return response(200, `{"data":[]}`), nil
		case "GET " + decisionsPro + "/models":
			return response(200, `{"models":[{"name":"gpt-6-luna"},{"name":"other"}]}`), nil
		case "POST " + decisionsPro + "/decisions", "POST https://judge.example/v1/decisions":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body["model"] != id || body["input"] != "red" || body["questions"].([]any)[0].(map[string]any)["type"] != "predicate" {
				t.Fatal(body)
			}
			requests++
			return response(200, `{"answers":[{"name":"red","type":"predicate","probability":1}],"usage":{"input_tokens":7}}`), nil
		default:
			t.Fatalf("wrong upstream: %s %s", r.Method, r.URL)
			return nil, nil
		}
	})
	meta := map[string]any{"api_key": "fixture", "models": []string{id, "forbidden"}}
	discover := func() []pluginapi.ModelInfo {
		v, failure := invoke(t, pluginabi.MethodModelForAuth, pluginapi.AuthModelRequest{AuthProvider: provider, Metadata: meta})
		if failure != nil {
			t.Fatal(failure)
		}
		return v.(pluginapi.ModelResponse).Models
	}
	if len(discover()) != 0 {
		t.Fatal("unexpected models")
	}
	req := pluginapi.ExecutorRequest{AuthProvider: provider, AuthMetadata: meta, SourceFormat: "openai-decisions", Model: id, Payload: []byte(`{"model":"gpt-6-luna","input":"red","questions":[{"type":"predicate","name":"red"}],"base_url":"https://wrong.example/v1","api_key":"client","provider":{"allow_fallbacks":true},"models":["paid"]}`)}
	for _, base := range []string{decisionsPro + "/decisions", "https://decisionsapi.pro/api/", "https://judge.example/v1/"} {
		meta["base_url"] = base
		if strings.Contains(base, "judge.example") {
			meta["models"] = []string{id}
			meta["image_models"] = []string{id}
		}
		models := discover()
		if len(models) != 1 || models[0].ID != id || !models[0].SupportsDecisions || !slices.Contains(models[0].SupportedInputModalities, "image") {
			t.Fatal(models)
		}
		v, failure := invoke(t, pluginabi.MethodExecutorExecute, req)
		if failure != nil || !strings.Contains(string(v.(pluginapi.ExecutorResponse).Payload), `"input_tokens":7`) {
			t.Fatal(failure)
		}
	}
	if requests != 3 {
		t.Fatal("unexpected inference count", requests)
	}
}
