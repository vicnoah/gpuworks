# gpuworks-runner: Basalt

`gpuworks/gpuworks-runner:cuda13.0-basalt<version>-rN` is the official
[Basalt](https://github.com/jesdga95/basalt) release archive (MIT),
`basalt-v<version>-linux-x64.tar.gz`, unchanged, under `/opt/basalt`, on
`nvidia/cuda:13.0.3-runtime-ubuntu24.04`. The matrix entry is `cuda13.0-basalt0.7.0`
in [../runner-images/matrix.yaml](../runner-images/matrix.yaml).

The archive holds the engine (`bin/basalt`, `basalt-bench`, `basalt-probe`,
`basalt-vision`), the Python server (`serve/`) and the data it reads, but no CUDA
libraries and no Python environment. The CUDA runtime base supplies cudart and cuBLAS,
the only CUDA libraries the engine links; the image adds the server's venv at
`/opt/basalt/.venv`, which `bin/basalt serve` execs. The archive is built with CUDA
13.0.2 for sm_120 (Blackwell consumer and workstation cards), so the host needs an
R580 driver or newer; upstream warns that 615 drivers before 615.71.09 make replies
loop.

There is no adapter: inference templates start `/opt/basalt/bin/basalt serve PACK`
with the platform's host, port and served name (see the `nvfp4-basalt-…` profile of
`qwen/qwen4-35b-a3b`). Basalt runs on GPU 0 of the cards the container sees, which is
the card the platform assigned.

## Build and publish

```sh
TAG=cuda13.0-basalt0.7.0-r1
docker build -t gpuworks/gpuworks-runner:$TAG build/basalt-runner
for ref in docker.io quay.io swr.cn-southwest-2.myhuaweicloud.com; do
  docker tag gpuworks/gpuworks-runner:$TAG $ref/gpuworks/gpuworks-runner:$TAG
  docker push $ref/gpuworks/gpuworks-runner:$TAG
done
```

The Dockerfile checks the archive against its SHA-256. A host whose `RUN` steps
cannot reach GitHub directly needs `--build-arg HTTPS_PROXY=…`. After publishing, pin
the digest in the matrix entry's `artifact` and run `make image-manifest`.

## Checking a pack by hand

Inside a rented GPU container without a container runtime, run the archive natively
with the CUDA 13 runtime from pip:

```sh
tar xzf basalt-v0.7.0-linux-x64.tar.gz && cd basalt-v0.7.0-linux-x64
python3 -m venv .venv && .venv/bin/pip install -r requirements.txt "nvidia-cuda-runtime==13.0.*" "nvidia-cublas==13.0.*"
export LD_LIBRARY_PATH=$PWD/.venv/lib/python3.12/site-packages/nvidia/cu13/lib
bin/basalt-bench --model Qwen4-35B-A3B-NVFP4.basalt -t conv,struct,prose -r 3 --seed 42 -- --kv int8 --ple-io ram
```
