package modelmetadata

import (
	"context"
	"path"
	"slices"
	"strings"
)

// parseBasalt recognizes a directory of Basalt packs (.basalt files, for
// example jesdga/Qwen4-35B-A3B-Basalt): each pack is a whole model in one file
// - weights, tokenizer, chat protocol, drafters and vision tower - that the
// Basalt engine opens by path. The published repositories hold one pack beside
// the card and its images, so the directory is one entry.
func parseBasalt(ctx context.Context, in Input, files FileView) (RuleResult, error) {
	items, err := files.ReadDir(ctx, in.Path)
	if err != nil {
		return RuleResult{}, err
	}
	var packs []string
	for _, item := range items {
		if !item.IsDir && strings.HasSuffix(strings.ToLower(item.Name), ".basalt") {
			packs = append(packs, path.Join(in.Path, item.Name))
		}
	}
	if len(packs) == 0 {
		return RuleResult{}, nil
	}
	slices.Sort(packs)
	return RuleResult{Entries: []Entry{{
		Path: in.Path, Format: "basalt", Files: packs, Independent: true,
		Supersedes: []string{"transformers", "modelscope"},
	}}}, nil
}
