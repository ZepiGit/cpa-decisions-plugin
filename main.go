package main

/*
#include <stdlib.h>
#include <stdint.h>

typedef struct { void *ptr; size_t len; } buffer;
typedef struct {
    uint32_t version;
    void *ctx;
    int (*call)(void *, const char *, const uint8_t *, size_t, buffer *);
    void (*release)(void *, size_t);
} host_api;
static int host_request(host_api *host, char *method, uint8_t *data, size_t len, buffer *out) {
    if (!host || !host->call || !host->release) return 1;
    return host->call(host->ctx, method, data, len, out);
}
static void host_release(host_api *host, buffer out) { host->release(out.ptr, out.len); }
typedef struct {
    uint32_t version;
    int (*call)(char *, uint8_t *, size_t, buffer *);
    void (*release)(void *, size_t);
    void (*shutdown)(void);
} plugin_api;
extern int decisionsCall(char *, uint8_t *, size_t, buffer *);
extern void decisionsFree(void *, size_t);
static void shutdown_plugin(void) {}
static void bind_plugin(plugin_api *out, uint32_t version) {
    *out = (plugin_api){version, decisionsCall, decisionsFree, shutdown_plugin};
}
*/
import "C"

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Keep the installed library, CPA credential type and store ID stable.
const provider = "openrouter-decisions"
const version = "1.2.0"

var hostAPI atomic.Pointer[C.host_api]

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.host_api, out *C.plugin_api) C.int {
	abi := C.uint32_t(pluginabi.ABIVersion)
	if host == nil || host.version != abi || out == nil {
		return 1
	}
	hostAPI.Store(host)
	C.bind_plugin(out, abi)
	return 0
}

//export decisionsFree
func decisionsFree(p unsafe.Pointer, size C.size_t) { C.free(p) }

//export decisionsCall
func decisionsCall(method *C.char, data *C.uint8_t, size C.size_t, out *C.buffer) (status C.int) {
	// Never let a Go panic cross the native plugin boundary into CPA.
	defer func() {
		if recover() != nil {
			status = 1
		}
	}()
	if method == nil || out == nil || (size != 0 && data == nil) {
		return 1
	}
	// The host owns the input buffer until this synchronous dispatch returns.
	result, failure := dispatch(C.GoString(method), unsafe.Slice((*byte)(unsafe.Pointer(data)), int(size)))
	raw, err := json.Marshal(struct {
		OK     bool             `json:"ok"`
		Result any              `json:"result,omitempty"`
		Error  *pluginabi.Error `json:"error,omitempty"`
	}{failure == nil, result, failure})
	if err != nil {
		return 1
	}
	out.ptr, out.len = C.CBytes(raw), C.size_t(len(raw))
	return 0
}

func callHost(method string, request, result any) bool {
	raw, err := json.Marshal(request)
	if err != nil {
		return false
	}
	name := C.CString(method)
	defer C.free(unsafe.Pointer(name))
	host := hostAPI.Load()
	var out C.buffer
	status := C.host_request(host, name, (*C.uint8_t)(unsafe.Pointer(&raw[0])), C.size_t(len(raw)), &out)
	if out.ptr == nil {
		return false
	}
	defer C.host_release(host, out)
	response := struct {
		OK     bool `json:"ok"`
		Result any  `json:"result"`
	}{Result: result}
	return status == 0 && json.Unmarshal(unsafe.Slice((*byte)(out.ptr), int(out.len)), &response) == nil && response.OK
}

func dispatch(method string, raw []byte) (any, *pluginabi.Error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		if !configureManagement(raw) {
			return nil, pluginabi.NewError("invalid_config", "Invalid new_provider_base_url: use an HTTPS API root or Decisions endpoint", 400)
		}
		return map[string]any{
			"schema_version": pluginabi.SchemaVersion,
			"metadata": pluginapi.Metadata{
				Name: "Decisions – Multi-Provider", Version: version, Author: "ZepiGit",
				GitHubRepository: "https://github.com/ZepiGit/cpa-decisions-plugin",
				ConfigFields: []pluginapi.ConfigField{{Name: "new_provider_base_url", Type: pluginapi.ConfigFieldTypeString, Default: origin,
					Description: "Default for NEW providers only. Open Decisions · Providers in the sidebar to manage each Base URL, API key and model list."}},
			},
			"capabilities": map[string]any{
				"model_provider": true, "executor": true, "executor_model_scope": "oauth", "management_api": true,
				"executor_input_formats":  []string{"openai-decisions"},
				"executor_output_formats": []string{"openai-decisions"},
			},
		}, nil
	case pluginabi.MethodManagementRegister:
		return managementRoutes(), nil
	case pluginabi.MethodManagementHandle:
		return manage(raw, callHost), nil
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		client.CloseIdleConnections()
		return struct{}{}, nil
	case pluginabi.MethodExecutorIdentifier:
		return map[string]string{"identifier": provider}, nil
	case pluginabi.MethodModelStatic:
		return pluginapi.ModelResponse{Provider: provider}, nil
	case pluginabi.MethodModelForAuth:
		var req pluginapi.AuthModelRequest
		if json.Unmarshal(raw, &req) != nil || req.AuthProvider != provider {
			return pluginapi.ModelResponse{}, nil
		}
		auth := credential(req.Metadata, req.StorageJSON)
		result := pluginapi.ModelResponse{Provider: provider}
		if auth.key == "" || len(auth.models) == 0 {
			return result, nil
		}
		catalog, failure := auth.catalog()
		if failure != nil {
			return nil, failure
		}
		for _, id := range auth.models {
			if model, ok := catalog[id]; ok {
				result.Models = append(result.Models, model)
			}
		}
		return result, nil
	case pluginabi.MethodExecutorExecute:
		var req pluginapi.ExecutorRequest
		if json.Unmarshal(raw, &req) != nil || req.AuthProvider != provider || req.Stream || req.SourceFormat != "openai-decisions" {
			return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "expected a non-streaming Decisions request", 400)
		}
		auth := credential(req.AuthMetadata, req.StorageJSON)
		if auth.key == "" {
			return nil, pluginabi.NewError("missing_credential", "missing or invalid Decisions credential or base_url", 503)
		}
		if !slices.Contains(auth.models, req.Model) {
			return nil, pluginabi.NewError(pluginabi.ErrorCodeModelNotFound, "model not allowed for this credential", 403)
		}
		catalog, failure := auth.catalog()
		if failure != nil {
			return nil, failure
		}
		model, ok := catalog[req.Model]
		if !ok {
			return nil, pluginabi.NewError(pluginabi.ErrorCodeModelNotFound, "model unavailable in Decisions catalog for this key", 403)
		}
		body, failure := auth.execute(req.Payload, model)
		if failure != nil {
			return nil, failure
		}
		return pluginapi.ExecutorResponse{Payload: body, Headers: http.Header{"Content-Type": {"application/json"}}}, nil
	default:
		return nil, pluginabi.NewError(pluginabi.ErrorCodeNotImplemented, "unsupported Decisions operation", 400)
	}
}
