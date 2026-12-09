package inferenceapi

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// MaxExampleBaseURLLength bounds the base URL an example is built for.
const MaxExampleBaseURLLength = 512

// ErrExampleBaseURL is a base URL ParseExampleBaseURL refuses.
var ErrExampleBaseURL = errors.New("example base URL must be an http or https origin")

// ExampleBaseURL is an origin examples send their requests to: a scheme
// (http or https) and a host, nothing else. Only ParseExampleBaseURL makes
// one.
type ExampleBaseURL struct {
	scheme, host string
}

// ParseExampleBaseURL accepts an origin as a browser states it
// ("https://gpu.example.com:8443"): http or https, a host of name, address
// and port characters, and no user, path, query or fragment. Anything else
// is ErrExampleBaseURL, since the address is written into a shell command
// a reader runs as it is.
func ParseExampleBaseURL(raw string) (ExampleBaseURL, error) {
	if raw == "" || len(raw) > MaxExampleBaseURLLength {
		return ExampleBaseURL{}, ErrExampleBaseURL
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" ||
		u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(raw, "#") {
		return ExampleBaseURL{}, ErrExampleBaseURL
	}
	if strings.IndexFunc(u.Host, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(".-:[]", r))
	}) >= 0 {
		return ExampleBaseURL{}, ErrExampleBaseURL
	}
	return ExampleBaseURL{scheme: u.Scheme, host: u.Host}, nil
}

// exampleAddress is how the snippets name the platform: shell text for the
// HTTP and WebSocket origins, and Python expressions for the same.
type exampleAddress struct {
	http, ws             string
	pythonHTTP, pythonWS string
}

// environmentAddress leaves the address to the reader's environment.
var environmentAddress = exampleAddress{
	http: "$GPUWORKS_URL", ws: "$GPUWORKS_WS_URL",
	pythonHTTP: `os.environ["GPUWORKS_URL"].rstrip("/")`, pythonWS: `os.environ["GPUWORKS_WS_URL"].rstrip("/")`,
}

func (b ExampleBaseURL) address() exampleAddress {
	ws := "ws"
	if b.scheme == "https" {
		ws = "wss"
	}
	httpOrigin, wsOrigin := b.scheme+"://"+b.host, ws+"://"+b.host
	return exampleAddress{http: httpOrigin, ws: wsOrigin, pythonHTTP: strconv.Quote(httpOrigin), pythonWS: strconv.Quote(wsOrigin)}
}
