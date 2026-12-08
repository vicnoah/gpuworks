package deploy

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

const (
	cmdPath        = "container_overrides.cmd_display"
	entrypointPath = "container_overrides.entrypoint_display"
)

// A command or entrypoint typed as text is read with the same rules as the
// extra_args text box: quotes group words, a backslash escapes outside single
// quotes, and the quote characters do not reach the argv.
func TestParseCommandDisplayReadsTextLikeTheArgumentsBox(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"double quoted value with a space": {
			text: `python -m sglang.launch_server --served-model-name "my model"`,
			want: []string{"python", "-m", "sglang.launch_server", "--served-model-name", "my model"},
		},
		"single quoted JSON": {
			text: `vllm serve /model --chat-template-kwargs '{"a": 1}'`,
			want: []string{"vllm", "serve", "/model", "--chat-template-kwargs", `{"a": 1}`},
		},
		"escaped quotes inside double quotes": {
			text: `serve --chat-template-kwargs "{\"a\": 1}"`,
			want: []string{"serve", "--chat-template-kwargs", `{"a": 1}`},
		},
		"escaped space outside quotes": {
			text: `serve --name my\ model`,
			want: []string{"serve", "--name", "my model"},
		},
		"quoted value after an equals sign": {
			text: `serve --served-model-name="my model" --port=30000`,
			want: []string{"serve", "--served-model-name=my model", "--port=30000"},
		},
		"unicode value": {
			text: `serve --served-model-name "模型 一号"`,
			want: []string{"serve", "--served-model-name", "模型 一号"},
		},
		"unicode whitespace separates words": {
			text: "serve　--port 30000",
			want: []string{"serve", "--port", "30000"},
		},
		"runs of spaces and tabs": {
			text: "  python   -m\tvllm.entrypoints.openai.api_server  \n",
			want: []string{"python", "-m", "vllm.entrypoints.openai.api_server"},
		},
		// The backslash rules are pinned case by case in
		// TestArgvTextBackslashFollowsPOSIX; one regex here shows both
		// fields read it alike.
		"backslash before an ordinary character inside double quotes": {
			text: `serve --pattern "^\d+$"`,
			want: []string{"serve", "--pattern", `^\d+$`},
		},
		"empty quoted argument": {
			text: `serve --suffix ''`,
			want: []string{"serve", "--suffix", ""},
		},
		"JSON argv": {
			text: `["python", "-m", "x y"]`,
			want: []string{"python", "-m", "x y"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseCommandDisplay(ParamFieldContainerCmd, tc.text)
			if err != nil {
				t.Fatalf("ParseCommandDisplay(%q) error = %v", tc.text, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ParseCommandDisplay(%q) = %q, want %q", tc.text, got, tc.want)
			}
			// The same text in the extra_args box gives the same words.
			if args, err := ParseArgsText(tc.text); err != nil || !slices.Equal(args, tc.want) {
				t.Fatalf("ParseArgsText(%q) = %q, %v; the two fields must read text alike", tc.text, args, err)
			}
		})
	}
}

// Text the tokenizer cannot read is refused on the field it came from, so
// evaluate puts the error on that control and create refuses the request
// instead of starting an engine with half a value.
func TestParseCommandDisplayRefusesUnreadableTextOnItsField(t *testing.T) {
	for name, tc := range map[string]struct {
		field, path, text string
	}{
		"unterminated double quote in cmd":        {ParamFieldContainerCmd, cmdPath, `serve --served-model-name "my model`},
		"unterminated single quote in entrypoint": {ParamFieldContainerEntrypoint, entrypointPath, `python -c 'print(1)`},
		"trailing escape":                         {ParamFieldContainerCmd, cmdPath, `serve --name \`},
		"empty":                                   {ParamFieldContainerCmd, cmdPath, ""},
		"only spaces":                             {ParamFieldContainerEntrypoint, entrypointPath, "  \t "},
		"empty JSON argv":                         {ParamFieldContainerCmd, cmdPath, "[]"},
		"broken JSON argv":                        {ParamFieldContainerEntrypoint, entrypointPath, `["python",`},
	} {
		t.Run(name, func(t *testing.T) {
			argv, err := ParseCommandDisplay(tc.field, tc.text)
			var paramErr *ParamError
			if !errors.As(err, &paramErr) || paramErr.Key != tc.field {
				t.Fatalf("ParseCommandDisplay(%q) = %q, %v; want a ParamError on %s", tc.text, argv, err, tc.field)
			}
			var product *messages.ProductError
			if !errors.As(err, &product) || product.Code() != messages.ErrorFieldInvalid || product.Params()["field"] != tc.path || product.Params()["detail"] == "" {
				t.Fatalf("ParseCommandDisplay(%q) = %v; want %s naming %s with a detail", tc.text, err, messages.ErrorFieldInvalid, tc.path)
			}
		})
	}
}

// FormatArgsText is the formatter that matches the command text: an argv
// written with it reads back as the same argv. No server path writes command
// text today; this guards the formatter extra_args shares with the command
// fields (evaluate's form values, stored ExtraArgsText), and is the one to
// use if the server ever pre-fills a command box.
func TestCommandDisplayRoundTripsThroughFormatArgsText(t *testing.T) {
	for _, argv := range [][]string{
		{"python", "-m", "sglang.launch_server", "--served-model-name", "my model"},
		{"serve", "--chat-template-kwargs", `{"a": 1}`, `it's`, `back\slash`},
		{"serve", "--suffix", "", "模型 一号", "tab\there"},
		// Whitespace the tokenizer splits on that is not ASCII must be
		// quoted too, or the next read splits the token.
		{"serve", "--name", "no\u00a0break", "ideographic\u3000space", "next\u0085line", "v\vf\f"},
		// A first token that starts with "[" is quoted, or the text reads
		// as a JSON array.
		{"[not-json", "--x"},
	} {
		text := FormatArgsText(argv)
		got, err := ParseCommandDisplay(ParamFieldContainerEntrypoint, text)
		if err != nil || !slices.Equal(got, argv) {
			t.Fatalf("ParseCommandDisplay(FormatArgsText(%q)) = %q, %v via %q", argv, got, err, text)
		}
		if again := FormatArgsText(got); again != text {
			t.Fatalf("display is not stable: %q then %q", text, again)
		}
	}
}

// A manual command is a shell script, not argv text: it never reaches the
// tokenizer, so a quote the tokenizer would call unterminated and a
// backslash it would drop are handed to the shell exactly as written.
func TestManualScriptIsNotReadAsArgvText(t *testing.T) {
	script := `python -c 'print(1)' && grep -E 'a\d+' /tmp/x; echo "it's" \
  --port 30000 --pattern "^\d+$" --open "unterminated`
	params := Params{ModelPath: "/model", APIPort: 30000, AssignedGPUs: 1, TensorParallel: 1, NNodes: 1}
	if _, err := ParseCommandDisplay(ParamFieldContainerCmd, script); err == nil {
		t.Fatalf("the script must be one the argv reading refuses, so the test proves it is not read")
	}
	if got := manualScript(t, manualInput(params, script)); !strings.Contains(got, script) {
		t.Fatalf("manual script = %q, want it to hold %q verbatim", got, script)
	}
}

// Inside double quotes a backslash escapes only what POSIX sh lets it escape
// there: \, ", $, ` and a newline. Before any other character it is an
// ordinary character and stays. Outside quotes a backslash escapes the next
// character, and inside single quotes it is literal. A backslash and a
// newline outside single quotes are a line continuation: both go, so
// multi-line text written with shell continuations reads as one line. The
// rule is the shared tokenizer's, so extra_args and both command fields read
// text the same way (GWKS-634).
func TestArgvTextBackslashFollowsPOSIX(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"regex in double quotes keeps its backslash": {`--pattern "^\d+$"`, []string{"--pattern", `^\d+$`}},
		"escaped double quote":                       {`--name "a\"b"`, []string{"--name", `a"b`}},
		"escaped dollar":                             {`--name "\$x"`, []string{"--name", `$x`}},
		"escaped backtick":                           {"--name \"a\\`b\"", []string{"--name", "a`b"}},
		"escaped backslash":                          {`--path "a\\b"`, []string{"--path", `a\b`}},
		"windows path in double quotes":              {`--path "C:\models\qwen"`, []string{"--path", `C:\models\qwen`}},
		"JSON escape in double quotes":               {`--json "{\"a\": \"x\ny\"}"`, []string{"--json", `{"a": "x\ny"}`}},
		"line continuation in double quotes":         {"--name \"a\\\nb\"", []string{"--name", "ab"}},
		"backslash before a closing quote and more":  {`--name "a\\" "b"`, []string{"--name", `a\`, "b"}},
		"outside quotes a backslash still escapes":   {`--pattern a\d+ --name my\ model`, []string{"--pattern", "ad+", "--name", "my model"}},
		"line continuation between words":            {"--a 1 \\\n--b 2", []string{"--a", "1", "--b", "2"}},
		"line continuation before a blank":           {"--a 1 \\\n  --b 2", []string{"--a", "1", "--b", "2"}},
		"line continuation inside a word":            {"--a 1\\\n2 --b", []string{"--a", "12", "--b"}},
		"multi-line extra args":                      {"--a 1 \\\n  --b 2 \\\n  --c", []string{"--a", "1", "--b", "2", "--c"}},
		"continuation on the last line":              {"--a 1 \\\n", []string{"--a", "1"}},
		"continuation then trailing blanks":          {"--a 1 \\\n  \n", []string{"--a", "1"}},
		"single quotes keep every backslash":         {`--pattern '^\d+$' --name 'a\"b'`, []string{"--pattern", `^\d+$`, "--name", `a\"b`}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseArgsText(tc.text)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("ParseArgsText(%q) = %q, %v; want %q", tc.text, got, err, tc.want)
			}
			if cmd, err := ParseCommandDisplay(ParamFieldContainerCmd, "serve "+tc.text); err != nil || !slices.Equal(cmd, append([]string{"serve"}, tc.want...)) {
				t.Fatalf("ParseCommandDisplay(%q) = %q, %v; the command field must read text like extra_args", "serve "+tc.text, cmd, err)
			}
		})
	}
	// A trailing backslash is still refused, inside double quotes or not;
	// one that ends a line is a continuation (above), as in sh.
	for _, text := range []string{`--name x\`, `--name "x\`} {
		if got, err := ParseArgsText(text); err == nil {
			t.Fatalf("ParseArgsText(%q) = %q, want an error", text, got)
		}
	}
}

// The canonical form FormatArgsText writes is what the startup normalization
// stores in deployments.extra_args, so ADR 0020 decision 8 rests on two
// properties checked here over random tokens: the text reads back as the same
// argv, and it holds nothing a change to the tokenizer's quoting could read
// differently - no double quote anywhere outside single quotes, and outside
// single quotes no backslash except the one of a '\” quote escape.
func TestFormatArgsTextCanonicalForm(t *testing.T) {
	alphabet := []rune("ab-=#$`'\"\\[] \t\n\r\v\f\u00a0\u3000\u0085\u2028模")
	rng := rand.New(rand.NewPCG(634, 1))
	for range 20000 {
		argv := make([]string, rng.IntN(5)+1)
		for i := range argv {
			word := make([]rune, rng.IntN(6))
			for j := range word {
				word[j] = alphabet[rng.IntN(len(alphabet))]
			}
			argv[i] = string(word)
		}
		text := FormatArgsText(argv)
		got, err := ParseArgsText(text)
		if err != nil || !slices.Equal(got, argv) {
			t.Fatalf("ParseArgsText(FormatArgsText(%q)) = %q, %v via %q", argv, got, err, text)
		}
		if problem := canonicalFormProblem(text); problem != "" {
			t.Fatalf("FormatArgsText(%q) = %q: %s", argv, text, problem)
		}
	}
}

func TestCanonicalFormProblemCatchesWhatItChecks(t *testing.T) {
	for text, bad := range map[string]bool{`'a'\''b' c`: false, `a"b`: true, `a\b`: true, `'a' \x`: true, `'open`: true} {
		if got := canonicalFormProblem(text) != ""; got != bad {
			t.Fatalf("canonicalFormProblem(%q) flagged=%v, want %v", text, got, bad)
		}
	}
}

func canonicalFormProblem(text string) string {
	runes := []rune(text)
	inSingle := false
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case inSingle:
			if r == '\'' {
				inSingle = false
			}
		case r == '\'':
			inSingle = true
		case r == '"':
			return "a double quote outside single quotes"
		case r == '\\':
			if i+1 >= len(runes) || runes[i+1] != '\'' {
				return "a backslash outside single quotes that is not part of '\\''"
			}
			i++ // the escaped quote is a literal, not an opening quote
		}
	}
	if inSingle {
		return "an unterminated single quote"
	}
	return ""
}
