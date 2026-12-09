package api

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// The management API reads JSON request bodies one way
// (docs/reference/api-conventions.md, "请求体"): a body is one JSON value
// within the endpoint's size limit, and a key the request type does not
// declare - at any depth, case-insensitively as encoding/json matches keys -
// is refused with the key's path rather than ignored. A value of the wrong
// JSON type is refused with its path too. Fields typed any, map[string]any
// or json.RawMessage stay open: what is inside them is the endpoint's to
// judge.
const defaultJSONBodyLimit = 1 << 20

// jsonBody says how one endpoint reads its body. The zero value is the
// common case: required, at most defaultJSONBodyLimit bytes.
type jsonBody struct {
	// Limit is the body's size limit in bytes; zero is defaultJSONBodyLimit.
	Limit int64
	// Optional lets an empty body through, leaving dest as it was.
	Optional bool
	// Invalid writes the endpoint's own answer to a body that is not one
	// JSON value (or is too large); nil writes writeJSONBodyError's. A key
	// or a value the request type refuses is always answered by field
	// (writeJSONFieldError), whatever the endpoint answers otherwise.
	Invalid func(http.ResponseWriter, error)
	// FromAgent marks a body an agent sends (enrollment, reports) rather
	// than a management client: keys the server does not know are ignored,
	// since an agent newer than the server may send fields this server
	// predates. A value of the wrong type is still refused by field.
	FromAgent bool
}

// decodeJSONBody reads a required management write body of at most 1 MiB
// into dest, strictly. It writes the response and returns false when the
// body is refused.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dest any) bool {
	return decodeJSONBodyAs(w, r, dest, jsonBody{})
}

// decodeJSONBodyAs is decodeJSONBody with the endpoint's own rule.
func decodeJSONBodyAs(w http.ResponseWriter, r *http.Request, dest any, rule jsonBody) bool {
	noteRequestType(r, dest)
	raw, ok := readJSONBody(w, r, rule)
	if !ok {
		return false
	}
	if raw == nil {
		return true // an optional body left empty
	}
	return decodeJSONBytes(w, raw, dest, rule)
}

// rawRequestBody is the rule for a body a handler reads as bytes and hands
// on whole (a setting's value, a JSON-RPC message): up to 1 MiB, empty
// allowed, and a body it cannot read is 400 BAD_REQUEST.
var rawRequestBody = jsonBody{Limit: 1 << 20, Optional: true, Invalid: func(w http.ResponseWriter, err error) {
	writeErr(w, http.StatusBadRequest, err)
}}

// readJSONBody reads the body within rule's limit. It answers nil for an
// empty optional body, and writes the response and returns false when the
// body is too large, unreadable, or empty but required.
func readJSONBody(w http.ResponseWriter, r *http.Request, rule jsonBody) ([]byte, bool) {
	limit := rule.Limit
	if limit <= 0 {
		limit = defaultJSONBodyLimit
	}
	var raw []byte
	if r.Body != nil {
		var err error
		if raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, limit)); err != nil {
			rule.invalid(w, err)
			return nil, false
		}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if rule.Optional {
			return nil, true
		}
		rule.invalid(w, io.EOF)
		return nil, false
	}
	return raw, true
}

// decodeJSONBytes decodes a body readJSONBody read into dest by rule,
// writing the response and returning false when it is refused.
func decodeJSONBytes(w http.ResponseWriter, raw []byte, dest any, rule jsonBody) bool {
	field, refused, err := decodeJSONBodyBytes(raw, dest, !rule.FromAgent)
	switch {
	case refused:
		writeJSONFieldError(w, field)
		return false
	case err != nil:
		rule.invalid(w, err)
		return false
	}
	return true
}

// decodeJSONBodyBytes decodes raw into dest by the request body rules, for a
// handler that holds the body's bytes itself (a body it also reads another
// way, as the image import does its YAML form). refused is a key or value
// refused by its path (field); err is a body that is not one JSON value.
// strict refuses undeclared and duplicated keys; without it (an agent's
// body) they are read as encoding/json reads them.
func decodeJSONBodyBytes(raw []byte, dest any, strict bool) (field jsonFieldError, refused bool, err error) {
	if err := decodeJSONValue(raw, dest, strict); err != nil {
		if field, ok := jsonFieldErrorOf(raw, dest, err); ok {
			return field, true, nil
		}
		return jsonFieldError{}, false, err
	}
	// encoding/json keeps the last of a key stated twice; a strict body is
	// refused instead (duplicateJSONField).
	if strict {
		if path, found := duplicateJSONField(raw, reflect.TypeOf(dest)); found {
			return jsonFieldError{Field: path, Duplicate: true}, true, nil
		}
	}
	return jsonFieldError{}, false, nil
}

func (rule jsonBody) invalid(w http.ResponseWriter, err error) {
	if rule.Invalid != nil {
		rule.Invalid(w, err)
		return
	}
	writeJSONBodyError(w, err)
}

func decodeJSONValue(raw []byte, dest any, strict bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dest); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			err = errors.New("request body holds more than one JSON value")
		}
		return err
	}
	return nil
}

// jsonTokenDecoder reads raw token by token with numbers kept as written: the
// one decoder the body checks beside decodeJSONValue build (duplicateJSONField).
func jsonTokenDecoder(raw []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec
}

// writeJSONBodyError answers a body that is not one JSON value within its
// size limit: 413 when it is too large, 400 otherwise.
func writeJSONBodyError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		status = http.StatusRequestEntityTooLarge
	}
	writeProductError(w, status, ErrorFieldInvalid, "request body must contain one valid JSON object within the size limit", map[string]any{"field": "body", "detail": "request body must contain one valid JSON object within the size limit"})
}

// jsonFieldError is a key or a value of the body the request type refuses.
// Field is its path: object keys joined by ".", array elements as "[i]"
// (deployment.wake_on_request, roles.prefill.units[0].gpus). Expected is
// the JSON type the request type takes there, for a value of the wrong type.
type jsonFieldError struct {
	Field     string
	Unknown   bool
	Duplicate bool
	Expected  string
	// Accepted are the keys the object holding an unknown key takes, and
	// Suggest the one the unknown key most likely meant, when one is close:
	// a caller - a person or the assistant - corrects the request from the
	// refusal alone.
	Accepted []string
	Suggest  string
}

func writeJSONFieldError(w http.ResponseWriter, field jsonFieldError) {
	if field.Duplicate {
		writeProductError(w, http.StatusBadRequest, ErrorRequestFieldDuplicate,
			"request body field "+field.Field+" is stated more than once",
			map[string]any{"field": field.Field})
		return
	}
	if field.Unknown {
		params := map[string]any{"field": field.Field}
		message := "request body field " + field.Field + " is not part of this request"
		if len(field.Accepted) > 0 {
			params["accepted"] = field.Accepted
		}
		if field.Suggest != "" {
			params["did_you_mean"] = field.Suggest
			message += "; did you mean " + field.Suggest + "?"
		}
		writeProductError(w, http.StatusBadRequest, ErrorRequestFieldUnknown, message, params)
		return
	}
	params := map[string]any{"field": field.Field}
	message := "request body field " + field.Field + " has the wrong JSON type"
	if field.Expected != "" {
		params["expected"] = field.Expected
		message = "request body field " + field.Field + " must be a JSON " + field.Expected
	}
	writeProductError(w, http.StatusBadRequest, ErrorRequestFieldType, message, params)
}

// jsonFieldErrorOf names the field a strict decode refused. encoding/json
// reports an unknown key by its bare name, and a type error by Go field
// names (an embedded struct by its type name), so the path is found by
// walking the body against dest's type instead. Recognising the unknown-key
// error by its text is the adapter boundary of encoding/json, which has no
// typed error for it (ADR 0067, boundary classification).
func jsonFieldErrorOf(raw []byte, dest any, err error) (jsonFieldError, bool) {
	var typeErr *json.UnmarshalTypeError
	isType := errors.As(err, &typeErr)
	unknown, isUnknown := unknownJSONField(err)
	// Any other error the walk may still blame on a value by its path (a
	// ,string field given a number: encoding/json names no field for it),
	// looking at types only.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) == nil {
		if found, ok := walkJSONFields(doc, reflect.TypeOf(dest), "", isUnknown); ok {
			return found, true
		}
	}
	// The walk found nothing to blame (a type's own UnmarshalJSON refused
	// it): name what encoding/json named.
	if isUnknown {
		return jsonFieldError{Field: unknown, Unknown: true}, true
	}
	if !isType {
		return jsonFieldError{}, false
	}
	field := typeErr.Field
	if field == "" {
		return jsonFieldError{}, false
	}
	return jsonFieldError{Field: field, Expected: jsonTypeName(typeErr.Type)}, true
}

func unknownJSONField(err error) (string, bool) {
	const prefix = `json: unknown field "`
	text := err.Error()
	if !strings.HasPrefix(text, prefix) || !strings.HasSuffix(text, `"`) {
		return "", false
	}
	return text[len(prefix) : len(text)-1], true
}

var (
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// walkJSONFields finds the first key (in sorted order, at each level) or
// value of doc that type t does not take. Only what encoding/json itself
// would refuse is reported: a type that decodes itself, an interface or a
// field tagged ",string" is not looked into.
//
// unknown says whether an unknown key is to be reported; a lenient decode
// reports only a value of the wrong type.
func walkJSONFields(doc any, t reflect.Type, path string, unknown bool) (jsonFieldError, bool) {
	if doc == nil {
		return jsonFieldError{}, false
	}
	for t.Kind() == reflect.Pointer {
		if t.Implements(jsonUnmarshalerType) {
			return jsonFieldError{}, false
		}
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(jsonUnmarshalerType) || t.Implements(jsonUnmarshalerType) {
		return jsonFieldError{}, false
	}
	if _, isString := doc.(string); isString && (reflect.PointerTo(t).Implements(textUnmarshalerType) || t.Implements(textUnmarshalerType)) {
		return jsonFieldError{}, false
	}
	wrong := func() (jsonFieldError, bool) {
		return jsonFieldError{Field: fieldPathOrBody(path), Expected: jsonTypeName(t)}, true
	}
	switch t.Kind() {
	case reflect.Interface:
		return jsonFieldError{}, false
	case reflect.Bool:
		if _, ok := doc.(bool); !ok {
			return wrong()
		}
	case reflect.String:
		if _, ok := doc.(string); !ok {
			return wrong()
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number, ok := doc.(json.Number)
		if !ok {
			return wrong()
		}
		// A fraction where a whole number goes (placement.tp 1.5) is named
		// as such: "must be a JSON number" would not say what is wrong.
		if _, err := number.Int64(); err != nil {
			return jsonFieldError{Field: fieldPathOrBody(path), Expected: "integer"}, true
		}
	case reflect.Float32, reflect.Float64:
		if _, ok := doc.(json.Number); !ok {
			return wrong()
		}
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			if _, ok := doc.(string); ok {
				return jsonFieldError{}, false // []byte reads base64 text
			}
		}
		items, ok := doc.([]any)
		if !ok {
			return wrong()
		}
		for i, item := range items {
			if found, ok := walkJSONFields(item, t.Elem(), path+"["+strconv.Itoa(i)+"]", unknown); ok {
				return found, true
			}
		}
	case reflect.Map:
		object, ok := doc.(map[string]any)
		if !ok {
			return wrong()
		}
		for _, key := range sortedJSONKeys(object) {
			if found, ok := walkJSONFields(object[key], t.Elem(), joinFieldPath(path, key), unknown); ok {
				return found, true
			}
		}
	case reflect.Struct:
		object, ok := doc.(map[string]any)
		if !ok {
			return wrong()
		}
		fields := jsonFieldsOf(t)
		for _, key := range sortedJSONKeys(object) {
			field, known := fields.lookup(key)
			if !known {
				if !unknown {
					continue
				}
				accepted := fields.names()
				suggest := closestJSONName(key, accepted)
				if suggest != "" {
					suggest = joinFieldPath(path, suggest)
				}
				return jsonFieldError{Field: joinFieldPath(path, key), Unknown: true, Accepted: accepted, Suggest: suggest}, true
			}
			if field.quoted {
				// A ,string field takes its value as a JSON string (or null).
				if value := object[key]; value != nil {
					if _, isString := value.(string); !isString {
						return jsonFieldError{Field: joinFieldPath(path, key), Expected: "string"}, true
					}
				}
				continue
			}
			if found, ok := walkJSONFields(object[key], field.typ, joinFieldPath(path, key), unknown); ok {
				return found, true
			}
		}
	}
	return jsonFieldError{}, false
}

type jsonStructField struct {
	typ    reflect.Type
	quoted bool
}

type jsonStructFields map[string]jsonStructField

// names are the keys the struct takes, sorted.
func (f jsonStructFields) names() []string {
	out := make([]string, 0, len(f))
	for name := range f {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// closestJSONName is the accepted key an unknown one most likely meant: one
// that ends with it as a whole word (spec_name for template_spec_name) or
// contains it, else the nearest by edit distance within a third of its
// length; "" when none is close or two tie.
func closestJSONName(key string, accepted []string) string {
	key = strings.ToLower(key)
	var contains []string
	for _, name := range accepted {
		if strings.HasSuffix(name, "_"+key) || strings.HasPrefix(name, key+"_") || strings.Contains(name, "_"+key+"_") {
			contains = append(contains, name)
		}
	}
	if len(contains) == 1 {
		return contains[0]
	}
	if len(contains) > 1 {
		return ""
	}
	best, bestDist, tie := "", len(key)/3+1, false
	for _, name := range accepted {
		d := editDistance(key, name)
		switch {
		case d < bestDist:
			best, bestDist, tie = name, d, false
		case d == bestDist && best != "":
			tie = true
		}
	}
	if tie {
		return ""
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// lookup matches a key as encoding/json does: the exact name first, then
// case-insensitively.
func (f jsonStructFields) lookup(key string) (jsonStructField, bool) {
	if field, ok := f[key]; ok {
		return field, true
	}
	for name, field := range f {
		if strings.EqualFold(name, key) {
			return field, true
		}
	}
	return jsonStructField{}, false
}

// jsonFieldsOf lists the JSON names a struct decodes, with the fields of
// untagged embedded structs promoted as encoding/json promotes them.
func jsonFieldsOf(t reflect.Type) jsonStructFields {
	out := jsonStructFields{}
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		if sf.Anonymous && name == "" {
			embedded := sf.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				for key, field := range jsonFieldsOf(embedded) {
					if _, shadowed := out[key]; !shadowed {
						out[key] = field
					}
				}
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		out[name] = jsonStructField{typ: sf.Type, quoted: strings.Contains(","+options+",", ",string,")}
	}
	return out
}

func sortedJSONKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func joinFieldPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func fieldPathOrBody(path string) string {
	if path == "" {
		return "body"
	}
	return path
}

// jsonTypeName is the JSON type a Go type decodes from.
func jsonTypeName(t reflect.Type) string {
	if t == nil {
		return ""
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	}
	return ""
}
