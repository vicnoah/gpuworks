package modelmetadata

import (
	"context"
	"path"
)

// parseFlareCore recognizes a packed Hyperflare runtime core as published on
// Hugging Face (for example local-inference-lab/DeepSeek-V4.1-Flash-1017-FLARE,
// branch gb202): the signed primary model.safetensors, the publisher profile
// publisher.json beside it, and the per-rank companions under deployments/
// (and weights/), which the primary names. Flare opens the core through its
// primary; the directory is one entry. The primary is not a Transformers
// checkpoint, so the Transformers reading of it (a checkpoint without a
// configuration) is superseded.
func parseFlareCore(ctx context.Context, in Input, files FileView) (RuleResult, error) {
	items, err := files.ReadDir(ctx, in.Path)
	if err != nil {
		return RuleResult{}, err
	}
	var primary, publisher, deployments bool
	for _, item := range items {
		switch {
		case !item.IsDir && item.Name == "model.safetensors":
			primary = true
		case !item.IsDir && item.Name == "publisher.json":
			publisher = true
		case item.IsDir && item.Name == "deployments":
			deployments = true
		}
	}
	if !primary || !publisher || !deployments {
		return RuleResult{}, nil
	}
	return RuleResult{Entries: []Entry{{
		Path: in.Path, Format: "flare", Independent: true,
		Files:      []string{path.Join(in.Path, "model.safetensors"), path.Join(in.Path, "publisher.json")},
		Supersedes: []string{"transformers", "modelscope"},
	}}}, nil
}
