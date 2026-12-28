// CLIProxyAPI v8.1.39 admits Decisions requests only after checking for an
// input and a question array. Frame System One into that envelope; CPA itself
// verifies the client key, chooses the credential and records usage.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ZepiGit/cpa-plugin-openrouter-decisions/internal/decisions"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8318", "loopback listener")
	proxy := flag.String("proxy", "http://127.0.0.1:8317", "local CLIProxyAPI origin")
	models := flag.String("models", "~typesafe/jev-latest", "comma-separated list of allowed model IDs")
	flag.Parse()
	mux := http.NewServeMux()
	allowed := strings.Split(*models, ",")
	for i := range allowed {
		allowed[i] = strings.TrimSpace(allowed[i])
	}
	mux.HandleFunc("POST /v1/systemone", adapter(strings.TrimRight(*proxy, "/")+"/v1/decisions", allowed))
	s := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 80 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Fatal(s.ListenAndServe())
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
}

func adapter(target string, allowed []string) http.HandlerFunc {
	client := &http.Client{Timeout: 55 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth == "" {
			fail(w, 401, "missing proxy authorization")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, decisions.MaxBody))
		if err != nil {
			fail(w, 413, "invalid or oversized System One request")
			return
		}
		framed, err := decisions.Frame(body, allowed)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		up, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(framed))
		if err != nil {
			fail(w, 500, "invalid local proxy URL")
			return
		}
		up.Header.Set("Authorization", auth)
		up.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(up)
		if err != nil {
			fail(w, 502, "local CLIProxyAPI unavailable")
			return
		}
		defer resp.Body.Close()
		for _, name := range []string{"Content-Type", "Retry-After", "X-Request-Id"} {
			if value := resp.Header.Get(name); value != "" {
				w.Header().Set(name, value)
			}
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}
}
