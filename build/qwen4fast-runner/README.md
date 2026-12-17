# gpuworks-runner: qwen4_fast

`gpuworks/gpuworks-runner:cuda12.8-qwen4fast<version>-rN` is the official
[qwen4_fast](https://github.com/chenwainuo/qwen4_fast) Linux release (Apache-2.0),
`qwen4_fast-linux-x86_64.tar.gz`, unchanged, under `/opt/qwen4_fast`, on
`nvidia/cuda:12.8.1-runtime-ubuntu24.04`, together with the project's server
(`tools/serve.py`, `tools/chat_ui.html`), the 12 GB expert profile and the license
from the release commit. The matrix entry is `cuda12.8-qwen4fast0.4.0` in
[../runner-images/matrix.yaml](../runner-images/matrix.yaml).

The archive holds two engines, both built with CUDA 12.8:

- `qwen4_fast`: Blackwell `sm_120a` (RTX 5090, RTX PRO 4500/6000), reads the
  `nvfp4/` pack of `chenwainuo/Qwen4-35B-A3B-qwen4_fast`;
- `qwen4_fast_iq`: `sm_86` / `sm_89` / `sm_120`, reads the GGUF I-quant packs
  (`ud_iq4_xs/`, `iq3_xxs/`).

They link cudart, cuBLAS and cuBLASLt 12, which the runtime base carries; the host
needs an R570 driver or newer. `serve.py` uses only the standard library, `tokenizers`
and `jinja2`, installed in `/opt/qwen4_fast/.venv`. It finds the engines in the parent
of its own directory, starts one with `--serve-stdin` and serves the OpenAI chat,
Anthropic Messages and Responses APIs on top. It holds one engine process and answers
one request at a time.

The image entrypoint is `serve.py`; inference templates pass the platform's host,
port and served name, the weight folders and the precision flags (see the
`…-qwen4fast-…` profiles of `qwen/qwen4-35b-a3b`). The engine runs on GPU 0 of the
cards the container sees, which is the card the platform assigned.

## Build and publish

```sh
TAG=cuda12.8-qwen4fast0.4.0-r1
docker build --provenance=false --sbom=false -t gpuworks/gpuworks-runner:$TAG build/qwen4fast-runner
for ref in docker.io quay.io swr.cn-southwest-2.myhuaweicloud.com; do
  docker tag gpuworks/gpuworks-runner:$TAG $ref/gpuworks/gpuworks-runner:$TAG
  docker push $ref/gpuworks/gpuworks-runner:$TAG
done
```

The Dockerfile checks the archive and every file taken from the release commit
against its SHA-256. A host whose `RUN` steps cannot reach GitHub directly needs
`--build-arg HTTPS_PROXY=…`. After publishing, pin the digest in the matrix entry's
`artifact` and run `make image-manifest`.

## Checking a pack by hand

Inside a rented GPU container without a container runtime, run the release natively
with the CUDA 12.8 runtime from pip:

```sh
tar xzf qwen4_fast-linux-x86_64.tar.gz   # next to tools/serve.py from the release commit
python3 -m venv .venv && .venv/bin/pip install tokenizers jinja2 "nvidia-cuda-runtime-cu12==12.8.*" "nvidia-cublas-cu12==12.8.*"
.venv/bin/python tools/serve.py --models-dir <repo snapshot> --track nvfp4 --fp6 --kv fp8 --max-seq 262144
```

`serve.py` adds the pip CUDA libraries to the engine's `LD_LIBRARY_PATH` itself.
