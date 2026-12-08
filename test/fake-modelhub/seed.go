package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultRepo is the repository the seed command writes: a Qwen3-shaped
// model a few MiB in size. Its tensors have the shapes its config.json
// declares and its tokenizer is a byte-level BPE, so registration reads a
// real architecture and size, and an engine that only checks the files
// (test/fake-engine) starts on it. Its weights are random: it is not a
// model to infer with.
const DefaultRepo = "gpuworks-fixture/tiny-qwen3"

// tinyShape is the architecture of the seeded model.
var tinyShape = struct {
	Hidden, Intermediate, Layers, Heads, KVHeads, HeadDim, Vocab int
}{Hidden: 256, Intermediate: 512, Layers: 2, Heads: 4, KVHeads: 2, HeadDim: 64, Vocab: 4096}

// specialTokens follow the byte tokens in the vocabulary.
var specialTokens = []string{"<|endoftext|>", "<|im_start|>", "<|im_end|>"}

type tensor struct {
	Name  string
	Shape []int
}

// tinyTensors are the model's tensors, split into the two shards they are
// written to.
func tinyTensors() [2][]tensor {
	s := tinyShape
	var shards [2][]tensor
	shards[0] = append(shards[0], tensor{"model.embed_tokens.weight", []int{s.Vocab, s.Hidden}})
	for layer := 0; layer < s.Layers; layer++ {
		p := fmt.Sprintf("model.layers.%d.", layer)
		shard := min(layer, 1)
		shards[shard] = append(shards[shard],
			tensor{p + "input_layernorm.weight", []int{s.Hidden}},
			tensor{p + "post_attention_layernorm.weight", []int{s.Hidden}},
			tensor{p + "self_attn.q_proj.weight", []int{s.Heads * s.HeadDim, s.Hidden}},
			tensor{p + "self_attn.k_proj.weight", []int{s.KVHeads * s.HeadDim, s.Hidden}},
			tensor{p + "self_attn.v_proj.weight", []int{s.KVHeads * s.HeadDim, s.Hidden}},
			tensor{p + "self_attn.o_proj.weight", []int{s.Hidden, s.Heads * s.HeadDim}},
			tensor{p + "self_attn.q_norm.weight", []int{s.HeadDim}},
			tensor{p + "self_attn.k_norm.weight", []int{s.HeadDim}},
			tensor{p + "mlp.gate_proj.weight", []int{s.Intermediate, s.Hidden}},
			tensor{p + "mlp.up_proj.weight", []int{s.Intermediate, s.Hidden}},
			tensor{p + "mlp.down_proj.weight", []int{s.Hidden, s.Intermediate}},
		)
	}
	shards[1] = append(shards[1], tensor{"model.norm.weight", []int{s.Hidden}})
	return shards
}

// seed writes the default repository under root/<DefaultRepo>. An existing
// repository there is left alone, so a host keeps the commit id it had.
func seed(root string) (string, error) {
	final := filepath.Join(root, filepath.FromSlash(DefaultRepo))
	if _, err := os.Stat(final); err == nil {
		return final, nil
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return "", err
	}
	// Written beside it under a hidden name (which serving skips) and
	// renamed into place, so an interrupted seed leaves no half repository.
	dir, err := os.MkdirTemp(filepath.Dir(final), ".seed-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := writeTiny(dir); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return "", err
	}
	return final, os.Rename(dir, final)
}

// writeTiny writes the default repository's files into dir.
func writeTiny(dir string) error {
	s := tinyShape
	files := map[string]any{
		"config.json": map[string]any{
			"architectures": []string{"Qwen3ForCausalLM"}, "model_type": "qwen3",
			"hidden_size": s.Hidden, "intermediate_size": s.Intermediate, "num_hidden_layers": s.Layers,
			"num_attention_heads": s.Heads, "num_key_value_heads": s.KVHeads, "head_dim": s.HeadDim,
			"vocab_size": s.Vocab, "max_position_embeddings": 4096, "max_window_layers": s.Layers,
			"rms_norm_eps": 1e-6, "rope_theta": 1000000, "hidden_act": "silu", "attention_bias": false,
			"tie_word_embeddings": true, "torch_dtype": "bfloat16", "use_cache": true,
			"bos_token_id": 256, "eos_token_id": 258,
		},
		"generation_config.json": map[string]any{"bos_token_id": 256, "eos_token_id": []int{258, 256}, "do_sample": true, "temperature": 0.7, "top_p": 0.8},
		"tokenizer_config.json": map[string]any{
			"tokenizer_class": "Qwen2Tokenizer", "model_max_length": 4096, "bos_token": nil,
			"eos_token": "<|im_end|>", "pad_token": "<|endoftext|>", "clean_up_tokenization_spaces": false,
			"chat_template": "{% for message in messages %}{{'<|im_start|>' + message['role'] + '\n' + message['content'] + '<|im_end|>' + '\n'}}{% endfor %}{% if add_generation_prompt %}{{ '<|im_start|>assistant\n' }}{% endif %}",
		},
		"tokenizer.json": byteLevelTokenizer(),
	}
	for name, body := range files {
		raw, err := json.MarshalIndent(body, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), append(raw, '\n'), 0o644); err != nil {
			return err
		}
	}
	weightMap := map[string]string{}
	var total int64
	shards := tinyTensors()
	random := rand.New(rand.NewSource(1))
	for i, tensors := range shards {
		name := fmt.Sprintf("model-%05d-of-%05d.safetensors", i+1, len(shards))
		size, err := writeSafetensors(filepath.Join(dir, name), tensors, random)
		if err != nil {
			return err
		}
		total += size
		for _, t := range tensors {
			weightMap[t.Name] = name
		}
	}
	index, _ := json.MarshalIndent(map[string]any{"metadata": map[string]any{"total_size": total}, "weight_map": weightMap}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "model.safetensors.index.json"), append(index, '\n'), 0o644); err != nil {
		return err
	}
	readme := "---\nlicense: apache-2.0\nlibrary_name: transformers\npipeline_tag: text-generation\n---\n\n" +
		"# tiny-qwen3\n\nA Qwen3-shaped test fixture with random weights, served by gpuworks's fake model hub. Not a model to infer with.\n"
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(readme), 0o644); err != nil {
		return err
	}
	attributes := "*.safetensors filter=lfs diff=lfs merge=lfs -text\n"
	return os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte(attributes), 0o644)
}

// byteLevelTokenizer is a tokenizers-format byte-level BPE: one token per
// byte (in GPT-2's byte-to-unicode spelling) and the special tokens, no
// merges.
func byteLevelTokenizer() map[string]any {
	vocab := map[string]int{}
	for b, r := range byteRunes() {
		vocab[string(r)] = b
	}
	added := []map[string]any{}
	for i, token := range specialTokens {
		vocab[token] = 256 + i
		added = append(added, map[string]any{"id": 256 + i, "content": token, "single_word": false,
			"lstrip": false, "rstrip": false, "normalized": false, "special": true})
	}
	byteLevel := map[string]any{"type": "ByteLevel", "add_prefix_space": false, "trim_offsets": false, "use_regex": true}
	return map[string]any{
		"version": "1.0", "truncation": nil, "padding": nil, "added_tokens": added, "normalizer": nil,
		"pre_tokenizer": byteLevel, "post_processor": byteLevel, "decoder": byteLevel,
		"model": map[string]any{"type": "BPE", "dropout": nil, "unk_token": nil, "continuing_subword_prefix": "",
			"end_of_word_suffix": "", "fuse_unk": false, "byte_fallback": false, "vocab": vocab, "merges": []string{}},
	}
}

// byteRunes is GPT-2's bytes_to_unicode: printable bytes stand for
// themselves, the rest are shifted past 255.
func byteRunes() [256]rune {
	var out [256]rune
	next := rune(256)
	for b := 0; b < 256; b++ {
		if (b >= '!' && b <= '~') || (b >= 0xA1 && b <= 0xAC) || (b >= 0xAE && b <= 0xFF) {
			out[b] = rune(b)
			continue
		}
		out[b] = next
		next++
	}
	return out
}

// writeSafetensors writes the tensors as BF16 in the safetensors format and
// returns the bytes of tensor data written (what an index's total_size
// counts).
func writeSafetensors(path string, tensors []tensor, random *rand.Rand) (int64, error) {
	sorted := append([]tensor(nil), tensors...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	header := map[string]any{"__metadata__": map[string]string{"format": "pt"}}
	var offset int64
	for _, t := range sorted {
		n := int64(2)
		for _, d := range t.Shape {
			n *= int64(d)
		}
		header[t.Name] = map[string]any{"dtype": "BF16", "shape": t.Shape, "data_offsets": []int64{offset, offset + n}}
		offset += n
	}
	raw, err := json.Marshal(header)
	if err != nil {
		return 0, err
	}
	if pad := len(raw) % 8; pad != 0 {
		raw = append(raw, []byte(strings.Repeat(" ", 8-pad))...)
	}
	out := make([]byte, 0, 8+len(raw)+int(offset))
	out = binary.LittleEndian.AppendUint64(out, uint64(len(raw)))
	out = append(out, raw...)
	for _, t := range sorted {
		norm := strings.HasSuffix(t.Name, "norm.weight")
		elements := 1
		for _, d := range t.Shape {
			elements *= d
		}
		for i := 0; i < elements; i++ {
			value := float32(1)
			if !norm {
				value = float32(random.NormFloat64() * 0.02)
			}
			out = binary.LittleEndian.AppendUint16(out, uint16(math.Float32bits(value)>>16))
		}
	}
	return offset, os.WriteFile(path, out, 0o644)
}
