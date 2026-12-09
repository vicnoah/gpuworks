package inferenceapi

import (
	"errors"
	"strings"
	"testing"
)

// An example base URL is an origin a browser states: http or https, a host
// with an optional port. A user, a path (even "/"), a query, a fragment, a
// host with shell or URL metacharacters, or one longer than the cap is
// refused, since the address is written into a command a reader runs.
func TestParseExampleBaseURL(t *testing.T) {
	for _, raw := range []string{"http://localhost", "https://gpu.example.com:8443", "http://10.0.0.5:8800", "https://[::1]:8443"} {
		if _, err := ParseExampleBaseURL(raw); err != nil {
			t.Errorf("%q refused: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"", "localhost:8800", "ftp://gpu.example.com", "javascript:alert(1)", "https://", "https://user:pw@gpu.example.com",
		"https://gpu.example.com/", "https://gpu.example.com/console", "https://gpu.example.com?x=1", "https://gpu.example.com?",
		"https://gpu.example.com#top", "https://gpu.example.com#", "https://gpu$(id).example.com", "https://gpu%22.example.com",
		"https://" + strings.Repeat("a", MaxExampleBaseURLLength) + ".com",
	} {
		if _, err := ParseExampleBaseURL(raw); !errors.Is(err, ErrExampleBaseURL) {
			t.Errorf("%q accepted (err %v)", raw, err)
		}
	}
}

// An example built for a base URL sends to it - curl, its follow-ups and
// Python, and the WebSocket origin of the same scheme for realtime - and
// keeps the API key a placeholder; one built without names the environment
// variables, exactly as before.
func TestBuildExampleAtWritesTheAddress(t *testing.T) {
	at, err := ParseExampleBaseURL("https://gpu.example.com:8443")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := BuildExampleAt(Operation{Type: OperationChat}, "served", at)
	if err != nil {
		t.Fatal(err)
	}
	wantCurl := "curl -X POST \"https://gpu.example.com:8443/v1/chat/completions\" \\\n" +
		"  -H \"Authorization: Bearer $GPUWORKS_API_KEY\" \\\n" +
		"  -H \"Content-Type: application/json\" \\\n" +
		"  --data '" + string(chat.Request.Body) + "'"
	if chat.Curl != wantCurl {
		t.Fatalf("chat curl =\n%s\nwant\n%s", chat.Curl, wantCurl)
	}
	if !strings.Contains(chat.Python, "base_url = \"https://gpu.example.com:8443\"\n") || strings.Contains(chat.Python, "GPUWORKS_URL") || !strings.Contains(chat.Python, "os.environ['GPUWORKS_API_KEY']") {
		t.Fatalf("chat python =\n%s", chat.Python)
	}

	realtime, err := BuildExampleAt(Operation{Type: OperationRealtime}, "served", at)
	if err != nil {
		t.Fatal(err)
	}
	if want := `websocat wss://gpu.example.com:8443/v1/realtime?model=served -H="Authorization: Bearer $GPUWORKS_API_KEY"`; realtime.Curl != want {
		t.Fatalf("realtime curl = %s, want %s", realtime.Curl, want)
	}
	if !strings.Contains(realtime.Python, `url = "wss://gpu.example.com:8443" + "/v1/realtime?model=served"`) {
		t.Fatalf("realtime python =\n%s", realtime.Python)
	}
	plain, err := ParseExampleBaseURL("http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	if insecure, _ := BuildExampleAt(Operation{Type: OperationRealtime}, "served", plain); !strings.HasPrefix(insecure.Curl, "websocat ws://localhost/v1/realtime") {
		t.Fatalf("realtime on http = %s", insecure.Curl)
	}

	video, err := BuildExampleAt(Operation{Type: OperationVideoGenerate}, "served", at)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(video.Curl, "$GPUWORKS_URL") || strings.Count(video.Curl, "https://gpu.example.com:8443/v1/") != 4 {
		t.Fatalf("async curl and its follow-ups =\n%s", video.Curl)
	}

	environment, err := BuildExample(Operation{Type: OperationChat}, "served")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(environment.Curl, "curl -X POST \"$GPUWORKS_URL/v1/chat/completions\"") || !strings.Contains(environment.Python, `base_url = os.environ["GPUWORKS_URL"].rstrip("/")`) {
		t.Fatalf("environment example =\n%s\n%s", environment.Curl, environment.Python)
	}
}
