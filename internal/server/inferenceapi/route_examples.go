package inferenceapi

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// BuildRouteExample renders a call of a declared route on the deployment's
// own address (ServePath), as BuildExample does for an operation. The route
// takes an opaque body, so the example sends an empty JSON object for a
// method with a body and none otherwise; a prefix route is called at its
// base path. baseURL nil leaves the address to GPUWORKS_URL.
func BuildRouteExample(route Route, servedName string, baseURL *ExampleBaseURL) (Example, error) {
	routes, err := NormalizeRoutes([]Route{route})
	if err != nil {
		return Example{}, err
	}
	route = routes[0]
	if strings.TrimSpace(servedName) == "" {
		servedName = "<served-model>"
	}
	at := environmentAddress
	if baseURL != nil {
		at = baseURL.address()
	}
	method := route.Methods[0]
	request := ExampleRequest{Method: method, Endpoint: ServePath(servedName, strings.TrimSuffix(route.Path, "*"))}
	withBody := method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch
	if withBody {
		request.ContentType = "application/json"
		request.Body = []byte("{}")
	}
	curl := []string{fmt.Sprintf("curl -X %s \"%s%s\"", method, at.http, request.Endpoint), "  -H \"Authorization: Bearer $GPUWORKS_API_KEY\""}
	python := []string{"import os", "import requests", "", "base_url = " + at.pythonHTTP,
		"headers = {\"Authorization\": f\"Bearer {os.environ['GPUWORKS_API_KEY']}\"}"}
	call := fmt.Sprintf("response = requests.request(%s, base_url + %s, headers=headers", strconv.Quote(method), strconv.Quote(request.Endpoint))
	if withBody {
		curl = append(curl, "  -H \"Content-Type: application/json\"", "  --data '{}'")
		python = append(python, "payload = {}")
		call += ", json=payload"
	}
	python = append(python, call+")", "response.raise_for_status()", "print(response.text)")
	return Example{Request: request, Curl: strings.Join(curl, " \\\n"), Python: strings.Join(python, "\n")}, nil
}
