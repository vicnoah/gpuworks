# runner 镜像矩阵

本目录遵循根目录规约。改 `matrix.yaml` 前先读本文件、[README](README.md) 的 Key conventions 和 [ADR 0098](../../docs/adr/0098-kv-offload-capability-of-an-image.md)。

- **键是封闭的。** 矩阵能写的键都在 `cmd/gpuworks-image-manifest/main.go` 的 `matrixFile` / `matrixItem` 里声明。生成器严格解码，写了未声明的键，`make image-manifest`、它的测试和 CI 都会报错。报错时不要改个名字重试，也不要把事实塞进 `note` 或 `args`。
- **新增镜像能力先写 ADR**（ADR 0098），例如能否执行 dGPU 显存限额、KV 卸载到哪一层。镜像能力只写在该档的 `capabilities` 下。
- **每项声明都要有真机证据**（ADR 0098 决策 9）。在该档的 `note` 里写清硬件型号、内核版本、镜像、日期和现象。不写机器地址和主机名。
- **tag 不可变。** 改了配方就升 `revision`（README 约定 1）。`id` 要符合 tag 文法，见根目录规约「内置镜像命名」。
- **改完先跑三项**：`make image-manifest`（并提交它生成的文件）、`go test ./cmd/gpuworks-image-manifest/`、`make test-runner-image-scripts`。
- **换掉内置模板正在用的镜像**，要先在真机上对该模板的模型做一次部署和对话，只做等价论证不够。
