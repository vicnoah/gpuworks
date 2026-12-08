package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The chat parts the console sends for attachments (ui playground api.ts) and
// the soak's multimodal line sends: an image as a data URL, audio as
// input_audio with base64 data and a format, beside text, in sync and stream.
func TestChatAcceptsImageAndAudioParts(t *testing.T) {
	server := httptest.NewServer(New(Options{Model: "omni", ResponseText: "a cat"}))
	defer server.Close()
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n"))
	wav := base64.StdEncoding.EncodeToString(fakeWAV)
	for _, part := range []string{
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,` + png + `"}}`,
		`{"type":"image_url","image_url":{"url":"https://example.invalid/cat.png"}}`,
		`{"type":"input_audio","input_audio":{"data":"` + wav + `","format":"wav"}}`,
		`{"type":"audio_url","audio_url":{"url":"data:audio/wav;base64,` + wav + `"}}`,
		`{"type":"video_url","video_url":{"url":"http://example.invalid/v.mp4"}}`,
	} {
		for _, stream := range []bool{false, true} {
			body := `{"model":"omni","stream":` + map[bool]string{false: "false", true: "true"}[stream] +
				`,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":[{"type":"text","text":"what is this?"},` + part + `]}]}`
			response := post(t, server.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
			got, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || !bytes.Contains(got, []byte("a cat")) {
				t.Fatalf("stream=%v part %s: status=%d body=%s", stream, part, response.StatusCode, got)
			}
		}
	}
}

// Parts vLLM parses without loading anything are accepted as it accepts
// them; parts it cannot parse or whose media it cannot load are refused with
// a 400 before any answer.
func TestChatPartsFollowVLLMParsing(t *testing.T) {
	server := httptest.NewServer(New(Options{Model: "omni"}))
	defer server.Close()
	send := func(content string) (int, string) {
		body := `{"model":"omni","messages":[{"role":"user","content":` + content + `}]}`
		response := post(t, server.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		defer response.Body.Close()
		var answer struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(response.Body).Decode(&answer)
		if response.StatusCode == http.StatusBadRequest && (answer.Error.Type != "invalid_request_error" || answer.Error.Message == "") {
			t.Fatalf("%s: 400 without an OpenAI-shaped error: %+v", content, answer)
		}
		return response.StatusCode, answer.Error.Message
	}
	for name, content := range map[string]string{
		"string parts":                  `["hello", "world"]`,
		"text part without text":        `[{"type":"text"}]`,
		"input_text and refusal":        `[{"type":"input_text","text":"x"},{"type":"refusal","refusal":"no"}]`,
		"untyped part with image_url":   `[{"image_url":{"url":"https://example.invalid/a.png"}}]`,
		"untyped part with input_audio": `[{"input_audio":{"data":"UklGRg==","format":"wav"}}]`,
		"input_image":                   `[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]`,
		"input_audio null is skipped":   `[{"type":"input_audio","input_audio":null}]`,
		"input_audio empty data":        `[{"type":"input_audio","input_audio":{"data":"","format":"mp3"},"uuid":"a1"}]`,
	} {
		if status, message := send(content); status != http.StatusOK {
			t.Fatalf("%s: status=%d %s, want 200 as vLLM parses it", name, status, message)
		}
	}
	for name, want := range map[string]struct{ content, message string }{
		"part without type":          {`[{"text":"x"}]`, "Missing 'type' field in multimodal part."},
		"type not a string":          {`[{"type":7}]`, "Invalid 'type' field in multimodal part."},
		"unknown part type":          {`[{"type":"image","image":"x"}]`, "Unknown part type: image"},
		"image data not base64":      {`[{"type":"image_url","image_url":{"url":"data:image/png;base64,***"}}]`, "cannot decode the media data"},
		"image data not encoded":     {`[{"type":"image_url","image_url":{"url":"data:image/png,raw"}}]`, "invalid data URL"},
		"image data not base64 type": {`[{"type":"image_url","image_url":{"url":"data:image/png;utf8,raw"}}]`, "Only base64 data URLs are supported for now."},
		"local file":                 {`[{"type":"image_url","image_url":{"url":"file:///etc/passwd"}}]`, "Cannot load local files without `--allowed-local-media-path`."},
		"unknown scheme":             {`[{"type":"video_url","video_url":{"url":"ftp://x/y.mp4"}}]`, "The URL must be either a HTTP, data or file URL."},
		"input_audio not base64":     {`[{"type":"input_audio","input_audio":{"data":"UklGR","format":"wav"}}]`, "cannot decode the media data"},
		"input_audio not an object":  {`[{"type":"input_audio","input_audio":"UklGRg=="}]`, "input_audio: Input should be a valid dictionary"},
		"input_audio without format": {`[{"type":"input_audio","input_audio":{"data":"UklGRg=="}}]`, "input_audio.format: Field required"},
		"input_audio without data":   {`[{"type":"input_audio","input_audio":{"format":"wav"}}]`, "input_audio.data: Field required"},
		"input_audio data a number":  {`[{"type":"input_audio","input_audio":{"data":7,"format":"wav"}}]`, "input_audio.data: Input should be a valid string"},
		"input_audio other format":   {`[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"flac"}}]`, "input_audio.format: Input should be 'wav' or 'mp3'"},
		"untyped input_audio string": {`[{"input_audio":"UklGRg=="}]`, "input_audio: Input should be a valid dictionary"},
		"content is a number":        {`7`, "content must be a string or an array"},
	} {
		if status, message := send(want.content); status != http.StatusBadRequest || !strings.Contains(message, want.message) {
			t.Fatalf("%s: status=%d message=%q, want 400 %q", name, status, message, want.message)
		}
	}
	// Text completions take a prompt, not parts: unaffected.
	response := post(t, server.URL+"/v1/completions", "application/json", strings.NewReader(`{"model":"omni","prompt":"x"}`))
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("completions status=%d", response.StatusCode)
	}
}

func editForm(t *testing.T, fields map[string]string, files map[string][]byte) (*bytes.Buffer, string) {
	t.Helper()
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	for name, value := range fields {
		_ = writer.WriteField(name, value)
	}
	for name, content := range files {
		file, err := writer.CreateFormFile(name, "in.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write(content)
	}
	_ = writer.Close()
	return &form, writer.FormDataContentType()
}

// POST /v1/images/edits follows the captured vLLM-Omni schema: multipart,
// prompt required, the source as image / image[] files or url / url[] fields,
// answered with ImageGenerationResponse (created and data required).
func TestImageEditsFollowsTheCapturedSchema(t *testing.T) {
	server := httptest.NewServer(New(Options{Model: "omni"}))
	defer server.Close()
	for name, request := range map[string]struct {
		fields map[string]string
		files  map[string][]byte
	}{
		"image file":     {map[string]string{"model": "omni", "prompt": "make it blue"}, map[string][]byte{"image": []byte("png")}},
		"image[] file":   {map[string]string{"prompt": "make it blue", "size": "512x512"}, map[string][]byte{"image[]": []byte("png")}},
		"url field only": {map[string]string{"prompt": "make it blue", "url": "https://example.invalid/a.png"}, nil},
	} {
		form, contentType := editForm(t, request.fields, request.files)
		response := post(t, server.URL+"/v1/images/edits", contentType, form)
		var answer struct {
			Created int64 `json:"created"`
			Data    []struct {
				B64JSON string `json:"b64_json"`
			} `json:"data"`
			OutputFormat string `json:"output_format"`
			Size         string `json:"size"`
		}
		err := json.NewDecoder(response.Body).Decode(&answer)
		_ = response.Body.Close()
		wantSize := request.fields["size"]
		if wantSize == "" {
			wantSize = "auto"
		}
		if err != nil || response.StatusCode != http.StatusOK || answer.Created == 0 || len(answer.Data) != 1 || answer.Data[0].B64JSON != fakePNGBase64 ||
			answer.OutputFormat != "png" || answer.Size != wantSize {
			t.Fatalf("%s: status=%d answer=%+v err=%v", name, response.StatusCode, answer, err)
		}
	}
	for name, request := range map[string]struct {
		fields map[string]string
		files  map[string][]byte
	}{
		"no prompt":   {nil, map[string][]byte{"image": []byte("png")}},
		"no image":    {map[string]string{"prompt": "x"}, nil},
		"empty image": {map[string]string{"prompt": "x"}, map[string][]byte{"image": {}}},
	} {
		form, contentType := editForm(t, request.fields, request.files)
		response := post(t, server.URL+"/v1/images/edits", contentType, form)
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte(`"message"`)) {
			t.Fatalf("%s: status=%d body=%s", name, response.StatusCode, body)
		}
		if name == "no prompt" && !bytes.Contains(body, []byte("'loc': 'body.prompt'")) {
			t.Fatalf("no prompt: body=%s, want vLLM's validation error on body.prompt", body)
		}
	}
	response := post(t, server.URL+"/v1/images/edits", "application/json", strings.NewReader(`{"prompt":"x"}`))
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("JSON body status=%d, want 400: the route is multipart only", response.StatusCode)
	}
	get, err := http.Get(server.URL + "/v1/images/edits")
	if err != nil {
		t.Fatal(err)
	}
	_ = get.Body.Close()
	if get.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d", get.StatusCode)
	}
}
