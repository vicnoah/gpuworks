package modelmetadata

import (
	"context"
	"path"
	"slices"
	"strings"
)

// parseStrata recognizes a directory of Strata's native packs (.strata files,
// for example strata-engine/Inkling-2-Mini-Strata): one model whose sizes and
// picture reader are separate pack files of the same directory, which the
// Strata engine opens by name. The directory is one entry, whatever builds it
// holds; a config.json beside the packs only carries the tokenizer's model
// description, so the Transformers reading of it is superseded.
func parseStrata(ctx context.Context, in Input, files FileView) (RuleResult, error) {
	items, err := files.ReadDir(ctx, in.Path)
	if err != nil {
		return RuleResult{}, err
	}
	var packs []string
	for _, item := range items {
		if !item.IsDir && strings.HasSuffix(strings.ToLower(item.Name), ".strata") {
			packs = append(packs, path.Join(in.Path, item.Name))
		}
	}
	if len(packs) == 0 {
		return RuleResult{}, nil
	}
	slices.Sort(packs)
	return RuleResult{Entries: []Entry{{
		Path: in.Path, Format: "strata", Files: packs, Independent: true,
		Supersedes: []string{"transformers", "modelscope"},
	}}}, nil
}
