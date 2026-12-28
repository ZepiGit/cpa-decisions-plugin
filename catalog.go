package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type account struct {
	key    string
	models []string
}

// Read both fields from the same record. Never inherit another record's model list.
func credential(meta map[string]any, storage []byte) account {
	if len(meta) == 0 {
		if json.Unmarshal(storage, &meta) != nil {
			return account{}
		}
	}
	key, _ := meta["api_key"].(string)
	ids, _ := meta["models"].([]any)
	a := account{key: strings.TrimSpace(key)}
	for _, v := range ids {
		id, ok := v.(string)
		if !ok || id == "" {
			return account{}
		}
		if !slices.Contains(a.models, id) {
			a.models = append(a.models, id)
		}
	}
	return a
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

// The catalog is filtered by OpenRouter for this key. Coalesce concurrent
// requests for one credential without blocking discovery for other accounts.
func modelsForKey(key string) (catalog, *pluginabi.Error) {
	id := sha256.Sum256([]byte(key))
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
	entry.models, entry.err = fetchCatalog(key)
	if entry.err != nil {
		cache.Lock()
		delete(cache.entries, id)
		cache.Unlock()
	}
	close(entry.ready)
	return entry.models, entry.err
}

func fetchCatalog(key string) (catalog, *pluginabi.Error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/models/user?output_modalities=decisions", nil)
	if err != nil {
		return nil, pluginabi.NewError("catalog", "cannot create catalog request", 500)
	}
	res, failure := send(req, key)
	if failure != nil && failure.HTTPStatus >= 500 && ctx.Err() == nil {
		// An initial discovery error leaves the auth unregistered until reload.
		res, failure = send(req.Clone(ctx), key)
	}
	if failure != nil {
		return nil, failure
	}
	defer res.Body.Close()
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
	if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&response) != nil || response.Data == nil {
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
