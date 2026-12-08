package handler

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// checkChatMessages validates the content parts of a chat request the way
// vLLM parses them before it loads any media (entrypoints/chat_utils.py,
// _parse_chat_message_content_mm_part and _parse_chat_message_content_part):
//
//   - a message's content is a string or an array of parts; a string part is text;
//   - a part with a known type takes its payload from the type's field
//     (text/input_text: text, thinking: thinking, refusal: refusal,
//     image_url/audio_url/video_url: <field>.url, input_audio: input_audio,
//     input_image: image_url, image_embeds: image_embeds); a text or refusal part
//     without it is skipped, as upstream logs and skips it;
//   - a part without a type is typed by the first media field it carries
//     (image_url, image_embeds, audio_url, input_audio, video_url), else it is
//     refused with "Missing 'type' field in multimodal part.";
//   - a type that is not a string is refused ("Invalid 'type' field ..."), an
//     unknown one with "Unknown part type: <type>";
//   - a media URL is loaded: http(s) is accepted (the fixture never fetches), a
//     data URL must be base64 and decode, a file URL needs
//     --allowed-local-media-path (never set here), any other scheme is refused;
//     input_audio becomes data:audio/<format>;base64,<data>.
//
// The fixture plays a model that accepts every modality: refusing a modality
// a model was not declared with is the gateway's check (proxy
// input_modalities.go). The answer is the configured text.
func checkChatMessages(raw json.RawMessage) error {
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &messages); err != nil {
		return fmt.Errorf("messages must be an array of message objects")
	}
	for index, message := range messages {
		content := strings.TrimSpace(string(message.Content))
		if content == "" || content == "null" || strings.HasPrefix(content, `"`) {
			continue
		}
		var parts []json.RawMessage
		if err := json.Unmarshal(message.Content, &parts); err != nil {
			return fmt.Errorf("messages[%d].content must be a string or an array of content parts", index)
		}
		for _, raw := range parts {
			if strings.HasPrefix(strings.TrimSpace(string(raw)), `"`) {
				continue
			}
			var part map[string]json.RawMessage
			if err := json.Unmarshal(raw, &part); err != nil {
				return fmt.Errorf("messages[%d].content parts must be strings or objects", index)
			}
			if err := checkPart(part); err != nil {
				return err
			}
		}
	}
	return nil
}

// partURL reads <field>.url of a part, or the field itself when it is a
// string; ok is false when there is none.
func partURL(part map[string]json.RawMessage, field string) (string, bool) {
	var url string
	if json.Unmarshal(part[field], &url) == nil && url != "" {
		return url, true
	}
	var nested struct {
		URL *string `json:"url"`
	}
	if json.Unmarshal(part[field], &nested) == nil && nested.URL != nil && *nested.URL != "" {
		return *nested.URL, true
	}
	return "", false
}

func checkPart(part map[string]json.RawMessage) error {
	partType := ""
	if raw, ok := part["type"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &partType) != nil {
			return fmt.Errorf("Invalid 'type' field in multimodal part.")
		}
	}
	if partType == "" {
		for _, field := range []string{"image_url", "image_embeds", "audio_url", "input_audio", "video_url"} {
			if raw, ok := part[field]; ok && (field != "input_audio" || string(raw) != "null") {
				partType = field
				break
			}
		}
		if partType == "" {
			return fmt.Errorf("Missing 'type' field in multimodal part.")
		}
	}
	switch partType {
	case "text", "input_text", "thinking", "refusal", "image_embeds":
		return nil
	case "image_url", "audio_url", "video_url":
		if url, ok := partURL(part, partType); ok {
			return loadMediaURL(url)
		}
		return nil
	case "input_image":
		if url, ok := partURL(part, "image_url"); ok {
			return loadMediaURL(url)
		}
		return nil
	case "input_audio":
		raw, present := part["input_audio"]
		if !present || string(raw) == "null" {
			return nil // vLLM skips a part whose content is None
		}
		audio, err := parseInputAudio(raw)
		if err != nil {
			return err
		}
		if audio.Data == "" {
			return nil // vLLM passes no audio on (the part may carry a uuid instead)
		}
		return loadMediaURL("data:audio/" + audio.Format + ";base64," + audio.Data)
	default:
		return fmt.Errorf("Unknown part type: %s", partType)
	}
}

type parsedInputAudio struct{ Data, Format string }

// parseInputAudio refuses what vLLM's request validation refuses before the
// chat template runs: the part's input_audio is the OpenAI InputAudio type,
// data a string and format "wav" or "mp3", both required. The messages use
// pydantic's wording for the field.
func parseInputAudio(raw json.RawMessage) (parsedInputAudio, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return parsedInputAudio{}, fmt.Errorf("input_audio: Input should be a valid dictionary")
	}
	var audio parsedInputAudio
	for _, f := range []struct {
		name string
		into *string
	}{{"data", &audio.Data}, {"format", &audio.Format}} {
		v, ok := fields[f.name]
		if !ok {
			return parsedInputAudio{}, fmt.Errorf("input_audio.%s: Field required", f.name)
		}
		if err := json.Unmarshal(v, f.into); err != nil || string(v) == "null" {
			return parsedInputAudio{}, fmt.Errorf("input_audio.%s: Input should be a valid string", f.name)
		}
	}
	if audio.Format != "wav" && audio.Format != "mp3" {
		return parsedInputAudio{}, fmt.Errorf("input_audio.format: Input should be 'wav' or 'mp3'")
	}
	return audio, nil
}

// loadMediaURL is vLLM's MediaConnector.load_from_url up to the bytes: the
// fixture checks that a data URL decodes and never fetches a remote one.
func loadMediaURL(url string) error {
	switch {
	case strings.HasPrefix(url, "http"):
		return nil
	case strings.HasPrefix(url, "data:"):
		spec, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ",")
		_, encoding, typed := strings.Cut(spec, ";")
		if !ok || !typed {
			return fmt.Errorf("invalid data URL: want data:<media type>;base64,<data>")
		}
		if encoding != "base64" {
			return fmt.Errorf("Only base64 data URLs are supported for now.")
		}
		if _, err := base64.StdEncoding.DecodeString(data); err != nil {
			return fmt.Errorf("cannot decode the media data: %v", err)
		}
		return nil
	case strings.HasPrefix(url, "file:"):
		return fmt.Errorf("Cannot load local files without `--allowed-local-media-path`.")
	default:
		return fmt.Errorf("The URL must be either a HTTP, data or file URL.")
	}
}

// imageEditsHandler serves vLLM-Omni's POST /v1/images/edits: multipart, a
// prompt and at least one source image (an image file part or a url field),
// answered with the same ImageGenerationResponse as generations.
func imageEditsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "multipart/form-data is required")
			return
		}
		if _, ok := r.MultipartForm.Value["prompt"]; !ok {
			// FastAPI's form validation, which vLLM answers as a 400.
			writeVLLMValidation(w, "body.prompt", "missing", "Field required")
			return
		}
		images := 0
		for _, field := range []string{"image", "image[]"} {
			for _, header := range r.MultipartForm.File[field] {
				file, err := header.Open()
				if err != nil {
					writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "cannot read uploaded image")
					return
				}
				n, err := io.Copy(io.Discard, file)
				_ = file.Close()
				if err != nil || n == 0 {
					writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "uploaded image is empty")
					return
				}
				images++
			}
		}
		for _, field := range []string{"url", "url[]"} {
			images += len(r.MultipartForm.Value[field])
		}
		if images == 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "at least one image or url is required")
			return
		}
		size := r.FormValue("size")
		if size == "" {
			size = "auto"
		}
		writeJSON(w, map[string]any{"created": time.Now().Unix(), "data": []any{map[string]string{"b64_json": fakePNGBase64}}, "output_format": "png", "size": size})
	}
}
