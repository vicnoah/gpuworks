# Unlimited-SVG

Baidu's open image-to-SVG model (MIT), built on DeepSeek-OCR: it rebuilds an image as editable SVG code.
The language model is MoE, 3.3B parameters in total and about 0.5B active per token; the BF16 weights are about 6.7 GB.
Recipe source: the vLLM usage on the [model card](https://huggingface.co/baidu/Unlimited-SVG) (the card uses 0.33.0, this template 0.34.0; the two process DeepSeek-OCR images the same way).

## Usage

- Send one user message with one image and the text `<image> SVG:`. The model is trained on that prompt only; a natural-language description does not do better.
  A request takes one image (`--limit-mm-per-prompt`), so start a new conversation for each image instead of sending a second one in the same conversation.
- The output is a single `<svg …>…</svg>`, often tens of thousands of tokens. Playground previews such a reply as SVG and can download it;
  it says so when `max_tokens` cuts the reply off, and a cut-off SVG is incomplete.
- Use `temperature` 0 (the default) for icons, charts, diagrams and CAD; 0.5–0.8 suits photos and natural scenes.
- Send images of any size: the server scales the long side to 2048 and pads with grey to a 2048 × 2048 square, as the model card's client does;
  the engine composites transparent backgrounds onto white.

Server-side default sampling (`--override-generation-config`): `temperature` 0, `top_p` 1, `repetition_penalty` 1,
`max_tokens` 30000; values a request gives explicitly win.

## Recipe notes

The model reads one 2048 × 2048 view without tiling. vLLM's DeepSeek-OCR support keeps the sizes in module constants
(1024 base, 640 tiles, tiling on) that its model code copies at import for image token counts, memory profiling and
encoder CUDA graphs, so `--mm-processor-kwargs` cannot change them all; without tiling it also stretches the image to a
square, changing its aspect ratio. The template's `pre_start_script` edits vLLM's processor file inside the container
before the engine starts: `BASE_SIZE` and `IMAGE_SIZE` become 2048, `CROP_MODE` False, and the stretch becomes a scale
with grey (127) padding. When the file does not read as expected the start fails, instead of quietly running at 1024 or
on a stretched image. The change stays in this instance's container and does not affect DeepSeek-OCR on the same image.

Covers NVIDIA Ampere and newer on amd64 only (the vLLM 0.34.0 runner image is amd64 only).

## Measured (RTX 3090 Ti 24 GB, 2026-12-01)

A Vast container node on the runveil runtime, vLLM 0.34.0. The pre-start script made all four edits in the container, and an
image counts as 1057 tokens at 2048; start to ready took about a minute with the weights and image already local. The KV cache
holds about 245K tokens, about 7.5 concurrent requests at 32K context. A 1200 × 600 transparent PNG chart came back as a
complete SVG (251 tokens) with the right aspect ratio and a white background; six concurrent requests all completed, 1832
tokens in 4–6 s. Shapes can be slightly off (a circle drawn as two arcs that do not quite meet): that is the model's own precision.

