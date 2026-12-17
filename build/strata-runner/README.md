# gpuworks-runner: Strata 0.2

`gpuworks/gpuworks-runner:cuda13.0-strata<version>-rN` is the official Strata image
(`ghcr.io/niko1221/strata:<version>-cuda13`, MIT, Terminal plus the prebuilt CUDA 13
engines for Qwen3.8-Flash-Next, Inkling-2-Mini and Hy4-Flash) with one layer on top:
`gpuworks-entrypoint.sh`, the GPUWorks callable adapter, as the entrypoint. Strata
itself is not rebuilt or patched. The matrix entry is
`cuda13.0-strata0.2.24` in [../runner-images/matrix.yaml](../runner-images/matrix.yaml).

The [Qwen4 Compact image recipe](QWEN4.md) uses the 0.2.28 OS layers and
the Qwen4 Lite CUDA engine.

## What the adapter does

The platform starts the container as
`gpuworks-entrypoint.sh --model <model mount> --host <bind> --port <port> [template args] [user args]`.
The adapter:

1. links every `.gguf` / `.strata` file under the read-only model mount (any depth)
   into a writable folder, so setup's finish marks never touch the mount;
2. turns `CUDA_VISIBLE_DEVICES` (the cards the agent assigned, numbered as
   `nvidia-smi` shows them in the container) into `--gpu N` / `--gpus A,B`, and
   ignores `--gpu` / `--gpus` in the arguments;
3. runs `setup.py --yes --no-start` in the bundle's own setup mode
   (`STRATA_CONTROL_INSTALL=1`: packages and engines come with the image, nothing is
   installed or compiled) with the remaining arguments (`--family`, `--model=<size>`,
   `--context`, `--kv`, `--vision`, `--parallel`, ...);
4. points setup's engine update feed at an empty folder, so a start never fetches a
   newer engine (`--feed` in the arguments overrides it);
5. adds the platform's served name (`--served-model-name`) to the run config's
   aliases;
6. for Hy4-Flash, sizes the host-RAM expert tier to the node
   (`gpuworks-ram-tier.py`, `--ram-experts-gb auto|setup|N`, default `auto`):
   setup plans it from an estimate of the experts the card holds, the engine
   places fewer, and every expert a too-small budget leaves over is read from the
   SSD on each use. `auto` raises the budget to what the container may still use
   (MemAvailable and the cgroup limit, less a reserve of 8 GiB or a tenth), capped
   at the pack's size; it never lowers setup's value and leaves SSD modes alone;
7. `exec`s `strata serve --config <run config> --host --port [--parallel N]` in the
   foreground. `--batch-groups`, `--max-queue` and `--queue-timeout` go to `serve`;
   `--batch-mtp` sets `STRATA_BATCH_MTP=1`.

For repeated options the last one wins, so a deployment's own arguments override
the template's.

## Build and publish

The image is assembled with [crane](https://github.com/google/go-containerregistry)
from the upstream image's layers, so the large engine layers are copied between
registries and never pass through a build machine:

```sh
TAG=cuda13.0-strata0.2.24-r3
mkdir -p layer/opt/strata && install -m 0755 gpuworks-entrypoint.sh layer/opt/strata/ && install -m 0644 gpuworks-ram-tier.py layer/opt/strata/
tar --owner=0 --group=0 --numeric-owner --mtime=2026-12-03 -C layer -cf adapter.tar opt
crane append --platform linux/amd64 -b ghcr.io/niko1221/strata:0.2.24-cuda13 \
  -f adapter.tar -t docker.io/gpuworks/gpuworks-runner:$TAG-stage
crane mutate docker.io/gpuworks/gpuworks-runner:$TAG-stage \
  --entrypoint /opt/strata/gpuworks-entrypoint.sh --cmd "" --env HOME=/root \
  -l ai.gpuworks.runner.engine=callable -l ai.gpuworks.runner.framework=strata \
  -l ai.gpuworks.runner.backend=cuda13.0 -t docker.io/gpuworks/gpuworks-runner:$TAG
crane copy docker.io/gpuworks/gpuworks-runner:$TAG quay.io/gpuworks/gpuworks-runner:$TAG
crane copy docker.io/gpuworks/gpuworks-runner:$TAG swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:$TAG
crane delete docker.io/gpuworks/gpuworks-runner:$TAG-stage
```

`HOME=/root` replaces the base's `/data/home`, which exists only after the base's own
entrypoint ran; Strata's state still lives under `/data` (`XDG_STATE_HOME`,
`XDG_CONFIG_HOME`, `STRATA_INSTALL_DIR`). The equivalent `Dockerfile` here builds the
same layout with `docker build` for local tests.

After publishing, pin the digest in the matrix entry's `artifact` and run
`make image-manifest`.

## Checking a build by hand

Without a container runtime (for example inside a rented GPU container), unpack the
upstream image's `/opt/strata` and run the adapter directly:

```sh
GPUWORKS_STRATA_DATA=/root/data CUDA_VISIBLE_DEVICES=0 \
  /opt/strata/gpuworks-entrypoint.sh --model /path/to/Q2_0 --host 0.0.0.0 --port 18080 \
  --family qwen --model=Q2_0 --context 131072 --kv int8 --vision yes --parallel 1
curl -s -H 'Accept: text/plain' localhost:18080/metrics    # vLLM-named Prometheus text
```
