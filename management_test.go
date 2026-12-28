package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestCredentialEditor(t *testing.T) {
	const oldKey = "private-test-key"
	var saved pluginapi.HostAuthSaveRequest
	calls := 0
	host := func(method string, input, output any) bool {
		calls++
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.Unmarshal([]byte(`{"files":[{"auth_index":"a","name":"one.json","provider":"openrouter-decisions"},{"auth_index":"b","name":"other.json","provider":"other"}]}`), output) == nil
		case pluginabi.MethodHostAuthGet:
			if input.(pluginapi.HostAuthGetRequest).AuthIndex != "a" {
				t.Fatal("read another provider")
			}
			*output.(*pluginapi.HostAuthGetResponse) = pluginapi.HostAuthGetResponse{Name: "one.json", AuthIndex: "a", JSON: json.RawMessage(`{"type":"openrouter-decisions","api_key":"private-test-key","base_url":"https://judge.example/v1","models":["test"],"priority":8}`)}
		case pluginabi.MethodHostAuthSave:
			saved = input.(pluginapi.HostAuthSaveRequest)
			output.(*pluginapi.HostAuthSaveResponse).Name = saved.Name
		default:
			t.Fatal(method)
		}
		return true
	}
	invokeUI := func(method, path, body string) pluginapi.ManagementResponse {
		raw, _ := json.Marshal(pluginapi.ManagementRequest{Method: method, Path: path, Body: []byte(body)})
		return manage(raw, host)
	}
	const path = "/v0/management" + accountsPath
	if invokeUI("GET", pagePath, "").StatusCode != 200 || invokeUI("POST", pagePath, "").StatusCode != 404 || calls != 0 {
		t.Fatal("public page accessed credentials")
	}
	res := invokeUI("GET", path, "")
	if res.StatusCode != 200 || bytes.Contains(res.Body, []byte(oldKey)) || bytes.Contains(res.Body, []byte("other.json")) || !bytes.Contains(res.Body, []byte("judge.example")) {
		t.Fatal("invalid credential projection")
	}
	const update = `{"id":"a","label":"New","base_url":"https://judge.example/v1","models":["new"]}`
	for _, bad := range []string{strings.Replace(update, "judge.example", "other.example", 1), strings.Replace(update, `"a"`, `"b"`, 1), strings.Replace(update, `"a"`, `""`, 1), strings.Replace(update, "https:", "http:", 1)} {
		if invokeUI("POST", path, bad).StatusCode < 400 || saved.Name != "" {
			t.Fatal("unsafe update")
		}
	}
	if invokeUI("POST", path, update).StatusCode != 200 || saved.Name != "one.json" || !bytes.Contains(saved.JSON, []byte(oldKey)) || !bytes.Contains(saved.JSON, []byte(`"priority":8`)) {
		t.Fatal("update lost credential details")
	}
	replace := strings.Replace(update, `"id":"a"`, `"id":"a","api_key":"replacement"`, 1)
	if invokeUI("POST", path, replace).StatusCode != 200 || bytes.Contains(saved.JSON, []byte(oldKey)) || !bytes.Contains(saved.JSON, []byte("replacement")) {
		t.Fatal("key rotation failed")
	}
}
