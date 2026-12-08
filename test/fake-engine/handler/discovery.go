package handler

import (
	_ "embed"
	"net/http"
)

// The captured engine schema preserves real required fields, refs and defaults.
//
//go:embed testdata/openapi/vllm-omni-cuda12.9-vllm0.25.1.json
var openAPIDocument []byte

func registerDiscovery(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("/v1/audio/voices", func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		writeJSON(w, map[string]any{"voices": append([]string{}, opts.Voices...), "uploaded_voices": []string{}})
	})
	mux.HandleFunc("/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoveryDocument)
	})
	mux.HandleFunc("/v1/realtime", realtimeHandler(opts))
}
