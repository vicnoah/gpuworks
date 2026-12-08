package runveil

import (
	"slices"
	"testing"
)

// runveil hands the environment to PRoot as exec's env list, one K=V entry per
// variable: a value with spaces, quotes or a newline stays one entry, and no
// argument carries it.
func TestPrepareKeepsEachEnvironmentValueWhole(t *testing.T) {
	awkward := map[string]string{
		"A": "x y", "B": `it's "q"`, "C": "$HOME `id` $(id)", "D": "line1\nline2",
		"E": "a=b=c", "F": "中文 值", "G": "",
	}
	spec := baseSpec(container(t, map[string]any{"Entrypoint": []string{"python3"}, "Env": []string{"PATH=/usr/bin:/bin"}}))
	spec.Env = awkward
	command, err := Prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range awkward {
		if !slices.Contains(command.Env, key+"="+want) {
			t.Errorf("env lacks %q: %q", key+"="+want, command.Env)
		}
	}
	for _, arg := range command.Argv {
		for _, value := range awkward {
			if value != "" && arg == value {
				t.Errorf("an environment value became an argument: %q", command.Argv)
			}
		}
	}
}
