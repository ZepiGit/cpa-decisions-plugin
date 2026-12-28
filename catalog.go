package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	origin       = "https://openrouter.ai/api/v1"
	decisionsPro = "https://decisionsapi.pro/api/v1"
)

type account struct {
	key, base           string
	models, imageModels []string
}

// Only the credential owner chooses the destination. A malformed override must
// not fall back to another service with the same bearer token.
func endpoint(meta map[string]any) string {
	value, set := meta["base_url"]
	if !set {
		return origin
	}
	s, _ := value.(string)
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return ""
	}
	u.Host = strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/decisions")
	switch u.Host {
	case "decisionsapi.pro", "openrouter.ai":
		if u.Path == "/api" {
			u.Path = "/api/v1"
		}
		if u.Path != "/api/v1" {
			return ""
		}
	}
	return u.String()
}

// Read both fields from the same record. Never inherit another record's model list.
func credential(meta map[string]any, storage []byte) account {
	if len(meta) == 0 {
		if json.Unmarshal(storage, &meta) != nil {
			return account{}
		}
	}
	key, _ := meta["api_key"].(string)
	a := account{key: strings.TrimSpace(key), base: endpoint(meta)}
	if a.base == "" || strings.HasPrefix(a.key, "sk_decisionsapi_") && a.base != decisionsPro || strings.HasPrefix(a.key, "sk-or-") && a.base != origin {
		return account{}
	}
	a.models = modelIDs(meta["models"])
	a.imageModels = modelIDs(meta["image_models"])
	return a
}

func modelIDs(raw any) []string {
	ids, _ := raw.([]any)
	var models []string
	for _, v := range ids {
		id, ok := v.(string)
		if !ok || id == "" || id != strings.TrimSpace(id) || strings.Contains(id, "*") {
			return nil
		}
		if !slices.Contains(models, id) {
			models = append(models, id)
		}
	}
	return models
}

type catalog map[string]pluginapi.ModelInfo

type catalogEntry struct {
	ready   chan struct{}
	expires time.Time
	models  catalog
	err     *pluginabi.Error
}

var cache = struct {
	sync.Mutex
	entries map[[32]byte]*catalogEntry
}{entries: make(map[[32]byte]*catalogEntry)}

func decisionModel(id, owner string, images bool) pluginapi.ModelInfo {
	input := []string{"text"}
	if images {
		input = append(input, "image")
	}
	return pluginapi.ModelInfo{
		ID: id, Name: id, DisplayName: id, OwnedBy: owner, Type: "model", Object: "model",
		SupportedInputModalities: input, SupportedOutputModalities: []string{"decisions"},
		SupportedGenerationMethods: []string{"decisions"}, SupportsDecisions: true, UserDefined: true,
	}
}

func (a account) catalog() (catalog, *pluginabi.Error) {
	if a.base != origin && a.base != decisionsPro {
		// An OpenAI /models list mixes chat and Decisions. Only the operator's
		// explicit list is authoritative for a custom Decisions endpoint.
		models := make(catalog, len(a.models))
		for _, id := range a.models {
			models[id] = decisionModel(id, "decisions", slices.Contains(a.imageModels, id))
		}
		return models, nil
	}
	id := sha256.Sum256([]byte(a.base + "\x00" + a.key))
	cache.Lock()
	now := time.Now()
	if entry := cache.entries[id]; entry != nil && now.Before(entry.expires) {
		cache.Unlock()
		<-entry.ready
		return entry.models, entry.err
	}
	for k, entry := range cache.entries {
		if !now.Before(entry.expires) {
			delete(cache.entries, k)
		}
	}
	entry := &catalogEntry{ready: make(chan struct{}), expires: now.Add(5 * time.Minute)}
	cache.entries[id] = entry
	cache.Unlock()
	entry.models, entry.err = a.fetchCatalog()
	if entry.err != nil {
		cache.Lock()
		delete(cache.entries, id)
		cache.Unlock()
	}
	close(entry.ready)
	return entry.models, entry.err
}

func (a account) fetchCatalog() (catalog, *pluginabi.Error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	path := "/models/user?output_modalities=decisions"
	if a.base == decisionsPro {
		path = "/models"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return nil, pluginabi.NewError("catalog", "cannot create catalog request", 500)
	}
	res, failure := send(req, a.key)
	if failure != nil && failure.HTTPStatus >= 500 && ctx.Err() == nil {
		// An initial discovery error leaves the auth unregistered until reload.
		res, failure = send(req.Clone(ctx), a.key)
	}
	if failure != nil {
		return nil, failure
	}
	defer res.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(res.Body, 8<<20))
	if a.base == decisionsPro {
		var response struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if decoder.Decode(&response) != nil || response.Models == nil {
			return nil, pluginabi.NewError("catalog", "invalid DecisionsAPI model catalog", 502)
		}
		models := make(catalog, len(response.Models))
		for _, m := range response.Models {
			if m.Name != "" {
				models[m.Name] = decisionModel(m.Name, "decisionsapi.pro", m.Name == "gpt-6-luna")
			}
		}
		return models, nil
	}
	var response struct {
		Data []struct {
			ID           string   `json:"id"`
			Name         string   `json:"name"`
			Created      int64    `json:"created"`
			Context      int64    `json:"context_length"`
			Endpoints    []string `json:"endpoints"`
			Architecture struct {
				Input  []string `json:"input_modalities"`
				Output []string `json:"output_modalities"`
			} `json:"architecture"`
			TopProvider struct {
				MaxCompletion int64 `json:"max_completion_tokens"`
			} `json:"top_provider"`
		} `json:"data"`
	}
	if decoder.Decode(&response) != nil || response.Data == nil {
		return nil, pluginabi.NewError("catalog", "invalid OpenRouter model catalog", 502)
	}
	models := make(catalog, len(response.Data))
	for _, m := range response.Data {
		if m.ID == "" || !slices.Equal(m.Architecture.Output, []string{"decisions"}) || !slices.Contains(m.Endpoints, "/api/v1/decisions") {
			continue
		}
		owner, _, _ := strings.Cut(strings.TrimPrefix(m.ID, "~"), "/")
		info := pluginapi.ModelInfo{
			ID: m.ID, Name: m.ID, DisplayName: m.Name, Created: m.Created, OwnedBy: owner,
			Type: "model", Object: "model", ContextLength: m.Context, MaxCompletionTokens: m.TopProvider.MaxCompletion,
			SupportedInputModalities: m.Architecture.Input, SupportedOutputModalities: m.Architecture.Output,
			SupportedGenerationMethods: []string{"decisions"}, SupportsDecisions: true, UserDefined: true,
		}
		if m.ID == "langchain/raven-1:free" {
			// The free endpoint's prompt limit is smaller than the model's context.
			info.InputTokenLimit = 16000
		}
		models[m.ID] = info
	}
	return models, nil
}
