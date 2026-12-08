package inferencecatalog

import (
	"path"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// LocalIdentity is the model ID a directory on a node is registered under,
// derived from its path alone (docs/how-to/download-and-sync-models.md,
// "本地目录的模型 ID 怎么得出").
type LocalIdentity struct {
	SourceID string
	// Suggestion is the one catalog repository whose name equals the
	// directory's name, set only when SourceID fell back to that name. It is
	// shown to the person registering, never filled in: two orgs publish
	// models under the same name, and a wrong ID attaches another model's
	// templates, launch arguments and weight check.
	Suggestion string
}

// KnownRepos maps every repository the catalog names, keyed by WeightRepoKey,
// to the spelling the catalog uses: a template's model ID, or a spec's weight
// source. Weight sources win, because they keep the repository's own case
// ("Qwen/Qwen3-0.6B") where template IDs are folded ("qwen/qwen3-0.6b"); among
// weight sources the smallest model row decides, independent of order.
func KnownRepos(modelIDs []string, specs []store.InferenceSpecWeightSources) map[string]string {
	out := map[string]string{}
	owner := map[string]uint{}
	for _, spec := range specs {
		sources, err := DecodeWeightSources(spec.WeightSources)
		if err != nil {
			continue
		}
		for _, source := range sources {
			repo := strings.TrimSpace(source.RepoID)
			key := WeightRepoKey(repo)
			if key == "" {
				continue
			}
			if have, ok := owner[key]; !ok || spec.ModelID < have {
				out[key], owner[key] = repo, spec.ModelID
			}
		}
	}
	for _, id := range modelIDs {
		id = strings.TrimSpace(id)
		if key := WeightRepoKey(id); key != "" {
			if _, ok := out[key]; !ok {
				out[key] = id
			}
		}
	}
	return out
}

// LocalDirectoryIdentity derives the model ID of the directory dir on a node.
// Nothing in a directory names its repository - config.json and the model card
// name a local path or a base model at best - so the path is the only
// evidence, and a guess there that the catalog cannot confirm is not taken:
//
//  1. A Hugging Face cache snapshot, <hub>/models--<org>--<name>/snapshots/<rev>,
//     is <org>/<name>: huggingface_hub writes the repository there, and a
//     repository ID cannot contain "--".
//  2. The last two components <org>/<name> are taken when the catalog knows
//     that repository; so is the last component alone for a repository without
//     an org. ModelScope writes "." in a name as "___" on disk, and either
//     spelling matches.
//  3. Otherwise the ID is the directory's name, with a Suggestion when exactly
//     one catalog repository has that name.
//
// A recognized repository takes the catalog's spelling when the catalog knows
// it. known is KnownRepos.
func LocalDirectoryIdentity(dir string, known map[string]string) LocalIdentity {
	clean := path.Clean("/" + strings.TrimSpace(dir))
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	n := len(parts)
	base := parts[n-1]
	if base == "" {
		return LocalIdentity{SourceID: strings.TrimSpace(dir)}
	}
	if n >= 3 && parts[n-2] == "snapshots" {
		if repo, ok := hubCacheRepo(parts[n-3]); ok {
			if spelled, ok := known[WeightRepoKey(repo)]; ok {
				repo = spelled
			}
			return LocalIdentity{SourceID: repo}
		}
	}
	if n >= 2 {
		if repo, ok := knownSpelling(known, parts[n-2]+"/"+base); ok {
			return LocalIdentity{SourceID: repo}
		}
	}
	if repo, ok := knownSpelling(known, base); ok {
		return LocalIdentity{SourceID: repo}
	}
	return LocalIdentity{SourceID: base, Suggestion: uniqueRepoNamed(known, base)}
}

// hubCacheRepo reads a huggingface_hub cache folder name: "models--" followed
// by the repository ID with "/" written as "--".
func hubCacheRepo(folder string) (string, bool) {
	rest, ok := strings.CutPrefix(folder, "models--")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "--")
	for _, part := range parts {
		if part == "" {
			return "", false
		}
	}
	switch len(parts) {
	case 1:
		return parts[0], true
	case 2:
		return parts[0] + "/" + parts[1], true
	}
	return "", false
}

// knownSpelling looks name up in known as written and with ModelScope's "___"
// read back as ".".
func knownSpelling(known map[string]string, name string) (string, bool) {
	for _, candidate := range modelScopeSpellings(name) {
		if repo, ok := known[WeightRepoKey(candidate)]; ok {
			return repo, true
		}
	}
	return "", false
}

func modelScopeSpellings(name string) []string {
	if restored := strings.ReplaceAll(name, "___", "."); restored != name {
		return []string{name, restored}
	}
	return []string{name}
}

// uniqueRepoNamed is the catalog repository whose name - the part after the
// org - is name, or "" when none or several are.
func uniqueRepoNamed(known map[string]string, name string) string {
	wanted := map[string]bool{}
	for _, candidate := range modelScopeSpellings(name) {
		wanted[WeightRepoKey(candidate)] = true
	}
	found := ""
	for key, repo := range known {
		if !wanted[key[strings.LastIndex(key, "/")+1:]] {
			continue
		}
		if found != "" {
			return ""
		}
		found = repo
	}
	return found
}
