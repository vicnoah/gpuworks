package modelmetadata

import (
	"context"
	"path"
	"slices"
	"strings"
)

// parseQwen4Fast recognizes the pre-packed weights of the qwen4_fast engine
// (chenwainuo/Qwen4-35B-A3B-qwen4_fast): engine packs (.q4b for the Blackwell
// engine, .q4iq for the I-quant engine) that the engine opens by path. The
// published repository keeps each pack set in its own folder (nvfp4/,
// ud_iq4_xs/, iq3_xxs/) beside tokenizer-compat/, and a template that mounts
// one folder downloads it under its repository path, so the packs are looked
// for in the directory and one level below. The directory is one entry; the
// FP8 n-gram shards in nvfp4/ple_fp8/ are not a Transformers checkpoint.
func parseQwen4Fast(ctx context.Context, in Input, files FileView) (RuleResult, error) {
	items, err := files.ReadDir(ctx, in.Path)
	if err != nil {
		return RuleResult{}, err
	}
	packs := qwen4FastPacks(in.Path, items)
	for _, item := range items {
		if !item.IsDir {
			continue
		}
		dir := path.Join(in.Path, item.Name)
		sub, err := files.ReadDir(ctx, dir)
		if err != nil {
			return RuleResult{}, err
		}
		packs = append(packs, qwen4FastPacks(dir, sub)...)
	}
	if len(packs) == 0 {
		return RuleResult{}, nil
	}
	slices.Sort(packs)
	return RuleResult{Entries: []Entry{{
		Path: in.Path, Format: "qwen4_fast", Files: packs, Independent: true,
		Supersedes: []string{"transformers", "modelscope", "gguf"},
	}}}, nil
}

func qwen4FastPacks(dir string, items []FileInfo) []string {
	var out []string
	for _, item := range items {
		name := strings.ToLower(item.Name)
		if !item.IsDir && (strings.HasSuffix(name, ".q4b") || strings.HasSuffix(name, ".q4iq")) {
			out = append(out, path.Join(dir, item.Name))
		}
	}
	return out
}
