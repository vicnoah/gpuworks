# gpuworks-runner: Hyperflare

`gpuworks/gpuworks-runner:cuda13.2-flare<version>-rN` is the official
[Hyperflare](https://github.com/NVIDIA/hyperflare-inference) release (Apache-2.0)
on `ubuntu:24.04`: the native `flare` server from the release archive
`flare-linux-amd64.tgz`, unchanged, at `/usr/local/bin/flare`, with the archive's
licence files under `/usr/share/doc/flare`. The matrix entry is `cuda13.2-flare0.5.3`
in [../runner-images/matrix.yaml](../runner-images/matrix.yaml).

Flare serves a prepared runtime core (weights, compiled SM120/SM121 kernels and
captured CUDA graphs). It needs no Python and no CUDA libraries in the image: it
loads the host driver's `libcuda.so.1`, which the NVIDIA container runtime mounts.
The release binary needs glibc 2.39, hence Ubuntu 24.04. `cuda13.2` in the tag is
the CUDA version the published cores are compiled with; the driver must support it.

There is no adapter: inference templates start `flare run` directly with the
platform's launch facts (see the `fp4-flare-…` profile of
`deepseek-ai/deepseek-v4.1-flash-1017`). Without `--gpus`, Flare takes the first N
GPUs visible in the container, N being the core's rank count, which are the GPUs the
platform assigned.

## Build and publish

The image is assembled with [crane](https://github.com/google/go-containerregistry)
from the release archive (checked against its SHA-256) and the pinned base, so no
Docker daemon is needed:

```sh
TAG=cuda13.2-flare0.5.3-r1
BASE=index.docker.io/library/ubuntu@sha256:b7521181b30c566b297c6b60a0a59124213353c05552c67c76285ffef2866486  # ubuntu:24.04, linux/amd64
curl -fsSLo flare.tgz https://github.com/NVIDIA/hyperflare-inference/releases/download/v0.5.3/flare-linux-amd64.tgz
echo "295b73363cb186a64b1440c20dc3377620a96b135fd320db3a4ed961c61b198f  flare.tgz" | sha256sum -c -
tar -xzf flare.tgz
mkdir -p layer/usr/local/bin layer/usr/share/doc/flare
install -m 0755 flare/flare layer/usr/local/bin/flare
cp -r flare/LICENSE flare/NOTICE flare/THIRD_PARTY_NOTICES.md flare/licenses flare/third_party layer/usr/share/doc/flare/
tar --owner=0 --group=0 --numeric-owner --mtime=2026-12-04 -C layer -cf flare-layer.tar usr
crane append --platform linux/amd64 -b $BASE -f flare-layer.tar -t docker.io/gpuworks/gpuworks-runner:$TAG-stage
crane mutate docker.io/gpuworks/gpuworks-runner:$TAG-stage \
  --entrypoint /usr/local/bin/flare --cmd --help --env HOME=/root \
  -l ai.gpuworks.runner.engine=callable -l ai.gpuworks.runner.framework=flare \
  -l ai.gpuworks.runner.backend=cuda13.2 \
  -l org.opencontainers.image.source=https://github.com/NVIDIA/hyperflare-inference \
  -l org.opencontainers.image.version=v0.5.3 \
  -t docker.io/gpuworks/gpuworks-runner:$TAG
crane delete docker.io/gpuworks/gpuworks-runner:$TAG-stage
crane copy docker.io/gpuworks/gpuworks-runner:$TAG quay.io/gpuworks/gpuworks-runner:$TAG
crane copy docker.io/gpuworks/gpuworks-runner:$TAG swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:$TAG
```

The equivalent [Dockerfile](Dockerfile) builds the same layout with `docker build`
for local tests. After publishing, pin the digest in the matrix entry's `artifact`
and run `make image-manifest`.

## Checking a core by hand

Without a container runtime (for example inside a rented GPU container), run the
binary from the release archive directly against a downloaded core; the
`--dangerously-*` pair accepts exactly the core publisher's key, which the first
start prints:

```sh
flare run /models/DeepSeek-V4.1-Flash-1017-FLARE/model.safetensors \
  --publisher-keys /models/DeepSeek-V4.1-Flash-1017-FLARE/publisher.json \
  --dangerously-approve-key <fingerprint> --dangerously-accept-publisher <namespace> \
  --host 0.0.0.0 --port 8000 --bypass-performance-check --embedding-table-storage ram
curl -s localhost:8000/metrics | grep -E '^flare_(generated_tokens|accepted_draft_tokens)_total'
```

`flare doctor` lists the host NVIDIA driver parameters Flare expects for tensor
parallelism over PCIe; `flare run` refuses to start without them unless given
`--bypass-performance-check`.
