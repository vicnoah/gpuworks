package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestDiscoveryServesCapturedSchemaAndConfiguredVoices(t *testing.T) {
	for _, voices := range [][]string{nil, {"vivian", "ryan"}} {
		handler := New(Options{Voices: voices})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", "/v1/audio/voices", nil))
		var got struct {
			Voices   []string `json:"voices"`
			Uploaded []string `json:"uploaded_voices"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if response.Code != 200 || !reflect.DeepEqual(got.Voices, append([]string{}, voices...)) || got.Uploaded == nil {
			t.Fatalf("voices=%s status=%d", response.Body, response.Code)
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", "/openapi.json", nil))
		if response.Code != 200 {
			t.Fatalf("schema status=%d", response.Code)
		}
		var captured, published map[string]any
		if err := json.Unmarshal(openAPIDocument, &captured); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &published); err != nil {
			t.Fatal(err)
		}
		for key, value := range captured {
			if key != "paths" && !reflect.DeepEqual(value, published[key]) {
				t.Fatalf("captured %s changed", key)
			}
		}
		capturedPaths := captured["paths"].(map[string]any)
		publishedPaths := published["paths"].(map[string]any)
		for path, value := range capturedPaths {
			if !reflect.DeepEqual(value, publishedPaths[path]) {
				t.Fatalf("captured route %s changed", path)
			}
		}
		if len(publishedPaths) != len(capturedPaths)+1 {
			t.Fatalf("published %d paths, want captured routes and transcription", len(publishedPaths))
		}
		var schema struct {
			Components struct {
				Schemas map[string]struct {
					Required []string `json:"required"`
				} `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &schema); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(schema.Components.Schemas["OpenAICreateSpeechRequest"].Required, []string{"input"}) {
			t.Fatal("required fields differ from engine")
		}
		for _, path := range []string{"/openapi.json", "/v1/audio/voices", "/v1/realtime"} {
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest("POST", path, nil))
			if response.Code != http.StatusMethodNotAllowed {
				t.Fatalf("POST %s status=%d", path, response.Code)
			}
		}
	}
}
