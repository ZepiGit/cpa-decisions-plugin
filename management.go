package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

//go:embed providers.html
var providersPage []byte

const pagePath = "/v0/resource/plugins/" + provider + "/providers"
const accountsPath = "/plugins/" + provider + "/accounts"

var defaultBase atomic.Value
var editLock sync.Mutex

type hostCall func(string, any, any) bool

func configureManagement(raw []byte) bool {
	var input struct {
		Config []byte `json:"config_yaml"`
	}
	var config struct {
		Base string `yaml:"new_provider_base_url"`
	}
	if json.Unmarshal(raw, &input) != nil || yaml.Unmarshal(input.Config, &config) != nil {
		return false
	}
	base := origin
	if config.Base != "" {
		base = endpoint(map[string]any{"base_url": config.Base})
		if base == "" {
			return false
		}
	}
	defaultBase.Store(base)
	return true
}

func managementRoutes() pluginapi.ManagementRegistrationResponse {
	return pluginapi.ManagementRegistrationResponse{
		Routes:    []pluginapi.ManagementRoute{{Method: "GET", Path: accountsPath}, {Method: "POST", Path: accountsPath}},
		Resources: []pluginapi.ResourceRoute{{Path: "/providers", Menu: "Decisions · Providers", Description: "Manage Decisions base URLs, API keys and models."}},
	}
}

// Only this projection is sent to the browser. Never expose the auth record,
// API key, host error payload, or arbitrary credential metadata.
type providerView struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Base     string   `json:"base_url"`
	Models   []string `json:"models"`
	Images   []string `json:"image_models"`
	Disabled bool     `json:"disabled"`
}

func reply(status int, data any) pluginapi.ManagementResponse {
	body, _ := json.Marshal(data)
	return pluginapi.ManagementResponse{StatusCode: status, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: body}
}

func manage(raw []byte, call hostCall) pluginapi.ManagementResponse {
	var req pluginapi.ManagementRequest
	if json.Unmarshal(raw, &req) != nil {
		return reply(400, "Invalid management request")
	}
	if req.Path == pagePath && req.Method == "GET" {
		return pluginapi.ManagementResponse{StatusCode: 200, Headers: http.Header{
			"Content-Type": {"text/html; charset=utf-8"}, "Cache-Control": {"no-store"},
			"Content-Security-Policy": {"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'self'; form-action 'none'; base-uri 'none'"},
		}, Body: providersPage}
	}
	// CPA only dispatches this path after management authentication. Never
	// perform host callbacks on the publicly accessible resource route.
	if req.Path != "/v0/management"+accountsPath || (req.Method != "GET" && req.Method != "POST") {
		return reply(404, "Unknown route")
	}
	var change struct {
		providerView
		Key string `json:"api_key"`
	}
	if req.Method == "POST" {
		if len(req.Body) > 65536 || json.Unmarshal(req.Body, &change) != nil {
			return reply(400, "Invalid provider settings")
		}
		editLock.Lock()
		defer editLock.Unlock()
	}
	var list struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if !call(pluginabi.MethodHostAuthList, struct{}{}, &list) {
		return reply(502, "Cannot list CPA credentials")
	}
	views := []providerView{}
	for _, entry := range list.Files {
		if entry.Provider != provider || entry.RuntimeOnly || entry.AuthIndex == "" || (req.Method == "POST" && entry.AuthIndex != change.ID) {
			continue
		}
		var file pluginapi.HostAuthGetResponse
		if !call(pluginabi.MethodHostAuthGet, pluginapi.HostAuthGetRequest{AuthIndex: entry.AuthIndex}, &file) || file.Name != entry.Name || file.AuthIndex != entry.AuthIndex {
			return reply(409, "Credential changed or unavailable. Reload the page.")
		}
		var meta map[string]any
		if json.Unmarshal(file.JSON, &meta) != nil || meta["type"] != provider {
			return reply(409, "Unexpected credential type. Reload the page.")
		}
		if req.Method == "POST" {
			return saveProvider(call, file.Name, meta, change.providerView, change.Key)
		}
		label, _ := meta["label"].(string)
		if label == "" {
			label = entry.Name
		}
		views = append(views, providerView{entry.AuthIndex, label, endpoint(meta), modelIDs(meta["models"]), modelIDs(meta["image_models"]), entry.Disabled})
	}
	if req.Method == "GET" {
		return reply(200, map[string]any{"providers": views, "default_base_url": defaultBase.Load()})
	}
	if change.ID != "" {
		return reply(404, "Unknown Decisions credential")
	}
	return saveProvider(call, "decisions-"+rand.Text()+".json", map[string]any{"type": provider}, change.providerView, change.Key)
}

func saveProvider(call hostCall, name string, meta map[string]any, view providerView, key string) pluginapi.ManagementResponse {
	base := endpoint(map[string]any{"base_url": view.Base})
	if base == "" {
		return reply(400, "Enter an HTTPS API root or /decisions endpoint without credentials or query parameters.")
	}
	key = strings.TrimSpace(key)
	if key == "" && (view.ID == "" || base != endpoint(meta)) {
		return reply(400, "Enter an API key for the new URL.")
	}
	if key != "" {
		meta["api_key"] = key
	}
	view.Label = strings.TrimSpace(view.Label)
	if view.Label == "" || len(view.Label) > 160 {
		return reply(400, "Enter a short provider name.")
	}
	meta["label"], meta["base_url"], meta["disabled"] = view.Label, base, view.Disabled
	// Decode the same JSON record used for model discovery and execution.
	meta["models"] = view.Models
	if len(view.Images) == 0 {
		delete(meta, "image_models")
	} else {
		meta["image_models"] = view.Images
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return reply(400, "Invalid provider settings")
	}
	a := credential(nil, raw)
	if a.key == "" || strings.ContainsAny(a.key, " \r\n\t") {
		return reply(400, "Check the API key and provider URL.")
	}
	if len(a.models) == 0 || len(a.models) != len(view.Models) || len(a.imageModels) != len(view.Images) {
		return reply(400, "Enter unique model IDs without wildcards.")
	}
	for _, id := range a.imageModels {
		if !slices.Contains(a.models, id) {
			return reply(400, "Image models must also be listed under Models.")
		}
	}
	if !view.Disabled && (base == origin || base == decisionsPro) {
		catalog, failure := a.catalog()
		if failure != nil {
			return reply(422, "Could not verify the provider catalog. Check the API key and try again.")
		}
		for _, id := range a.models {
			if _, ok := catalog[id]; !ok {
				return reply(422, "A model is not in this key’s Decisions catalog.")
			}
		}
	}
	var saved pluginapi.HostAuthSaveResponse
	if !call(pluginabi.MethodHostAuthSave, pluginapi.HostAuthSaveRequest{Name: name, JSON: raw}, &saved) || saved.Name != name {
		return reply(502, "CPA could not save the credential.")
	}
	return reply(200, "Provider saved")
}
