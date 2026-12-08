# Unlimited-SVG

百度开源的图转 SVG 模型（MIT），基于 DeepSeek-OCR：把一张图重建成可编辑的 SVG 代码。
语言部分是 MoE，总参数 3.3B、每 token 激活约 0.5B；BF16 权重约 6.7 GB。
配方来源：[模型卡](https://huggingface.co/baidu/Unlimited-SVG) 的 vLLM 用法（模型卡用 0.33.0，本模板用 0.34.0，两者的 DeepSeek-OCR 图像处理相同）。

## 怎么用

- 一条用户消息带一张图，文本只写 `<image> SVG:`。模型只按这句提示词训练，换成自然语言描述不会更好。
  每次请求只能带一张图（`--limit-mm-per-prompt`），所以每张图开一个新会话，不要在同一会话里接着发第二张。
- 输出是一整段 `<svg …>…</svg>`，常常上万 token。试验场会把这样的回复当作 SVG 预览，也能下载；
  回复因 `max_tokens` 截断时会提示，截断的 SVG 不完整。
- 图标、图表、流程图、CAD 用 `temperature` 0（默认）；照片和自然场景可以用 0.5–0.8。
- 任意尺寸的图都可以直接发：服务端按模型卡客户端的做法把长边缩放到 2048，再用灰色补成 2048 × 2048 方图；
  透明背景由引擎合成到白底。

服务端默认采样（`--override-generation-config`）：`temperature` 0、`top_p` 1、`repetition_penalty` 1、
`max_tokens` 30000，请求里显式给的值优先。

## 配方说明

模型按一张 2048 × 2048、不切块的图读入。vLLM 的 DeepSeek-OCR 实现把尺寸写成模块常量（底图 1024、切块 640、
默认切块），模型代码在导入时拷贝它们，用于图像 token 数、显存 profiling 和 encoder CUDA graph，
`--mm-processor-kwargs` 改不全；不切块时它还会把图直接拉伸成方图，长宽比会变。模板用 `pre_start_script`
在容器启动、引擎运行之前改 vLLM 的处理器文件：`BASE_SIZE`、`IMAGE_SIZE` 为 2048，`CROP_MODE` 为 False，
拉伸改为等比缩放后灰色（127）补边。文件内容和预期不符时让容器启动失败，不会悄悄按 1024 或拉伸的图运行。
改动只在本实例的容器里，不影响同一镜像上的 DeepSeek-OCR。

只覆盖 NVIDIA Ampere 及以上、amd64（vLLM 0.34.0 的 runner 镜像只有 amd64）。

## 实测（RTX 3090 Ti 24 GB，2026-12-01）

Vast 容器节点、runveil 运行时，vLLM 0.34.0。启动前脚本在容器里改中了四处，图像按 2048 计为 1057 个 token；
启动到就绪约 1 分钟（权重与镜像已在本地）。KV cache 约 24.5 万 token，32K 上下文下约 7.5 路并发。
1200 × 600 的透明 PNG 图表得到完整 SVG（251 token），长宽比与白底都正确；6 路并发全部完整返回，
合计 1832 token 用时 4–6 秒。图形会有小偏差（例如圆被画成两段不严格闭合的弧），属模型本身的精度。

