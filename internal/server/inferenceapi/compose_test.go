package inferenceapi

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestComposeRequestUsesFourLayersAndForcesRoutedModel(t *testing.T) {
	op := Operation{Type: OperationAudioSpeech, RequestDefaults: map[string]any{"task_type": "Base", "response_format": "wav"}, Inputs: []InputField{{Name: "ref_audio", Kind: "audio", Encoding: "data_url", Required: true}, {Name: "ref_text", Kind: "text", Required: true}}}
	got, err := ComposeRequest(op, "served", map[string]any{"input": "hello", "model": "attacker"}, map[string]any{"ref_audio": "data:audio/wav;base64,AA==", "ref_text": "hello"}, json.RawMessage(`{"response_format":"mp3","model":"attacker","speed":1.2}`))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(got, &body)
	want := map[string]any{"input": "hello", "task_type": "Base", "response_format": "mp3", "ref_audio": "data:audio/wav;base64,AA==", "ref_text": "hello", "speed": 1.2, "model": "served"}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("body=%v want=%v", body, want)
	}
	if _, err := ComposeRequest(op, "served", nil, map[string]any{"voice": "alloy"}, nil); err == nil {
		t.Fatal("undeclared input accepted")
	}
	if _, err := ComposeRequest(op, "served", nil, map[string]any{"ref_audio": []byte("raw")}, nil); err == nil {
		t.Fatal("invalid media value accepted")
	}
	dataURL, err := EncodeMediaInput(op.Inputs[0], "audio/wav", []byte("RIFF"))
	if err != nil || dataURL != "data:audio/wav;base64,UklGRg==" {
		t.Fatalf("dataURL=%s err=%v", dataURL, err)
	}

	// Multiple inputs validate list cardinality and options, and raw JSON keeps key order.
	decideOp := Operation{
		Type: OperationDecide,
		Inputs: []InputField{
			{Name: "audios", Kind: "audio", Encoding: "data_url", Required: true, Multiple: true, MaxItems: 2},
			{Name: "audio_roles", Kind: "select", Multiple: true, MaxItems: 2, Options: []string{"input", "reference", "comparison"}},
		},
	}
	composed, err := ComposeRequest(decideOp, "jev", map[string]any{
		"state":     "",
		"questions": json.RawMessage(`{"q":{"type":"choice","instructions":"Pick","criteria":{"speech":"S","music":"M","noise":"N"}}}`),
	}, map[string]any{
		"audios":      []string{"data:audio/wav;base64,AA==", "data:audio/wav;base64,AA=="},
		"audio_roles": []string{"reference", "comparison"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rawComposed := string(composed)
	if !(indexOf(rawComposed, `"speech"`) < indexOf(rawComposed, `"music"`) && indexOf(rawComposed, `"music"`) < indexOf(rawComposed, `"noise"`)) {
		t.Fatalf("ComposeRequest reordered RawMessage keys: %s", rawComposed)
	}
	if _, err := ComposeRequest(decideOp, "jev", nil, map[string]any{"audios": []string{}}, nil); err == nil {
		t.Fatal("empty multiple list accepted")
	}
	if _, err := ComposeRequest(decideOp, "jev", nil, map[string]any{"audios": []string{"a", "b", "c"}}, nil); err == nil {
		t.Fatal("multiple list above max_items accepted")
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
