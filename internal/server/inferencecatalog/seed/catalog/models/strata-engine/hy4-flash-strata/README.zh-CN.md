# Tencent Hy4-Flash（Strata）

腾讯的 [Hy4-Flash](https://huggingface.co/tencent/Hy4-flash)（220B 总参数、每 token 约 12B 激活的 MoE，带 Engram 查找表，腾讯 Hy 许可），用 [Strata](https://github.com/Niko1221/Strata) 的原生 `.strata` 格式和它专用的 `strata-hy4` 引擎运行：专家主要放在宿主机内存里，显卡缓存正在用的专家，67.6 GB 的 Engram 查找表直接从 SSD 流式读取。8 GB 显存的卡就能跑。

**CPU 需要支持 AVX2。** 显存放不下的专家由 CPU 计算，Strata 预编译的引擎按 AVX2 编译，运行时有 AVX-512 会改用 512 位内核。不支持 AVX2 的老 CPU 上引擎可能以 illegal instruction 退出；可以用 `grep -c avx2 /proc/cpuinfo` 确认节点 CPU 是否支持。

权重来自 [strata-engine/Hy4-Flash-Strata](https://huggingface.co/strata-engine/Hy4-Flash-Strata) 的固定提交 `995bac227ab7e0d221772be641e2b5954a9fac06`；ModelScope 上的同名仓库是逐字节一致的副本（文件的 SHA-256 与 Strata 0.2.24 钉住的一致）。

## 内置规格

| 规格 | 模型文件 | 宿主机内存 | 说明 |
| --- | ---: | ---: | --- |
| SQ-64 · 62 GB | 62.0 GB | 64 GB 起 | 主推，最小的一档 |
| SQ-96 · 90 GB | 89.6 GB | 96 GB 起 | 精度更接近原模型 |
| SQ-128 · 114 GB | 113.7 GB | 128 GB 起 | 最接近原模型 |

每档都另外需要 Engram 查找表（67.6 GB，放在 SSD 上）；仓库里还有图像编码器（0.9 GB），目前的引擎用不上。宿主机内存目前不参与准入（已知问题 T109），请按上表选内存足够的节点。每张卡至少 8 GiB 显存。

镜像与 Qwen3.8-Flash-Next（Strata）相同：`quay.io/gpuworks/gpuworks-runner:cuda13.0-strata0.2.24-r3`。

## 权重下载

平台按仓库下载权重，模板声明的是整个仓库（三种大小、Engram 表和图像编码器，共 334 GB），setup 再按 `--model=` 取所需的那个大小。如果只用一种大小，推荐在节点上只下需要的三个文件，再用「登记节点上已有目录」登记，例如 SQ-64：

```bash
hf download strata-engine/Hy4-Flash-Strata --revision 995bac227ab7e0d221772be641e2b5954a9fac06 \
  --include Hy4-Flash-SQ-64.strata --include Hy4-Flash-Engram-Q8.strata --include Hy4-Flash-Vision.strata \
  --include README.md --local-dir /opt/gpuworks/models/hy4-flash-strata
```

这样是约 131 GB。

分词器和对话模板直接从 `.strata` 包里导出（首次启动时 setup 执行 `strata-hy4 --export-tokenizer`），不需要另外下载。

## 参数

| 参数 | 模板取值 | 说明 |
| --- | --- | --- |
| `--vision` | `no` | 镜像里的 Hy4 引擎（0.1.67）还不能读图，模板显式关闭图像输入，只声明文本 |
| 上下文 | 不写，Strata 默认 128K | 自定义参数里写 `--context N` 修改，模型最长 1M |

Hy4 引擎一次只服务一个请求，不支持 `--parallel`，同时到达的请求在 Strata 内排队。

## 宿主机内存与专家摆放

Strata 把专家分在显存、内存和 SSD 三层：显存放不下的专家放在内存里由 CPU 计算，内存层也放不下的留在 SSD 上，每次用到都要读盘（O_DIRECT，不走页缓存），速度会掉到原来的三分之一左右。

Strata setup 按「显卡能放多少专家」的估算给内存层定预算，而引擎实际放进显存的专家比估算少，多出来的那部分就落到了 SSD。所以镜像的入口脚本在 setup 之后把 Hy4-Flash 的内存层预算调到容器还能用的内存（扣掉 8 GiB 或十分之一的余量，最多到模型包的大小），只调高、不调低，setup 选了纯 SSD 模式时不动。用自定义参数可以覆盖：

| 参数 | 含义 |
| --- | --- |
| `--ram-experts-gb auto` | 默认，按节点内存自动调整 |
| `--ram-experts-gb setup` | 用 setup 规划的值 |
| `--ram-experts-gb N` | 内存层固定 N GiB |

内存越大越快：宿主机内存能放下「模型包减去显存里的专家」时，所有专家都不再读盘。

## 实测

2026-12-04，Vast.ai 上的 RTX 4090 48 GB（Threadripper PRO 7975WX，376 GB 内存，NVMe），SQ-64，经平台部署，单请求，输出 512 token：

| 内存层预算 | 专家摆放 | 解码 tok/s | 首 token |
| --- | --- | ---: | ---: |
| setup 规划的 15.73 GB | 显存 35.4 GB、内存 16.9 GB、SSD 12.6 GB | 13～19 | 0.4～0.5 s |
| 入口脚本自动调整（57 GiB） | 显存 35.1 GB、内存 33.0 GB、SSD 0 | 49～53 | 0.2～0.36 s |

文本对话正常（思考与回答分开）。平台「评测」（从节点本机发压，随机输入约 150 token、输出 256 token）：单请求每用户约 50 tok/s，TPOT 约 21 ms，首 token P99 1.9 s。引擎一次只服务一个请求，2 路、4 路同时请求时总输出吞吐不变（约 36 tok/s，含首 token 时间），后到的请求排队。

评测的分词器用模板声明的腾讯官方文件（ModelScope `Tencent-Hunyuan/Hy4-flash` 的固定提交），它与 Strata 从包里导出的分词器逐字节一致。

## 监控指标

与其他 Strata 模板相同：`/metrics` 以 vLLM 的指标名返回 Prometheus 文本，模板按 vLLM 的内置映射读取。
