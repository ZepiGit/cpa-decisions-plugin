package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/ZepiGit/cpa-plugin-openrouter-decisions/internal/decisions"
)

const origin = "https://openrouter.ai/api/v1"

var client = &http.Client{
	Timeout:       45 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Only server-owned requests reach this client. Never echo upstream error bodies:
// they may contain credentials, prompts, or internal provider details.
func send(req *http.Request, key string) (*http.Response, *pluginabi.Error) {
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := client.Do(req)
	if err != nil {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "OpenRouter request failed", 502)
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	res.Body.Close()
	code := res.StatusCode
	if code < 400 {
		code = 502
	}
	kind := pluginabi.ErrorCodeRequestScoped
	switch {
	case code == 429:
		kind = pluginabi.ErrorCodeTransientRateLimit
	case code == 401 || code == 402 || res.StatusCode >= 500:
		kind = "openrouter_upstream"
	}
	failure := pluginabi.NewError(kind, fmt.Sprintf("OpenRouter: HTTP %d (%s)", res.StatusCode, http.StatusText(res.StatusCode)), code)
	failure.RetryAfterSeconds, _ = strconv.Atoi(res.Header.Get("Retry-After"))
	return nil, failure
}

func execute(raw []byte, key string, model pluginapi.ModelInfo) ([]byte, *pluginabi.Error) {
	request, err := decisions.Translate(raw, model.ID, model.SupportedInputModalities)
	if err != nil {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, err.Error(), 400)
	}
	body, err := json.Marshal(request)
	if err != nil || len(body) > decisions.MaxBody {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "invalid or oversized Decisions payload", 413)
	}
	req, err := http.NewRequest(http.MethodPost, origin+"/decisions", bytes.NewReader(body))
	if err != nil {
		return nil, pluginabi.NewError("invalid_request", "cannot create Decisions request", 500)
	}
	req.Header.Set("Content-Type", "application/json")
	res, failure := send(req, key)
	if failure != nil {
		return nil, failure
	}
	defer res.Body.Close()
	const maxResponse = 4 << 20
	resp, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(resp) > maxResponse {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "invalid or oversized OpenRouter response", 502)
	}
	out, err := request.Answers(resp)
	if err != nil {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, err.Error(), 502)
	}
	return out, nil
}
