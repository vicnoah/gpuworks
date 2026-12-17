# Qwen4 Compact CUDA 13 runner

The r1 linux/amd64 image contains the first two layers (OS and runtime
support) of the official Strata CUDA 13 image, followed by a layer containing
Control, the Qwen4 Lite engine and the GPUWorks callable adapter. This keeps
unrelated engines out of the Qwen4 download. The tested manifest is
`sha256:307f76e07bb3b26b4d71705f1aece75c77d5d68d401bc81f0d3684e69f358e20`.

| Component | Pin | Destination |
| --- | --- | --- |
| Upstream image | `ghcr.io/niko1221/strata@sha256:f39099f531b2ee7be4f441a8db774a31dad02d5ab84b71de331f82128d402951` | Original OS layers and CUDA runtime environment |
| Control | `strata-control-0.1.75.2-linux-x86_64.tar.gz` | `/opt/strata/qwen4-control` |
| CUDA engine | `strata-q4-lite-0.1.75.1-linux-x86_64-cuda-cuda13.tar.gz` | `/opt/strata/components/shapes/q4_lite/engine/qwen4-cuda13` |
| GPUWorks | `gpuworks-entrypoint.sh`, `gpuworks-ram-tier.py` | `/opt/strata` |

The tag's 0.2.28 identifies the Strata release. Control and the native engine
have their own versions. The engine directory includes the component manifest,
CUDA libraries and upstream license files. `GPUWORKS_STRATA_HOME` selects this
Control distribution. The adapter links the weights and tokenizer files from
the model mount, calls setup and execs the foreground HTTP server.
[Strata release](https://github.com/Niko1221/Strata/releases/tag/v0.2.28)

## Published image and model mount

The importable template selects
`swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:cuda13.0-strata0.2.28-r1`.
To fetch the exact linux/amd64 image used for the measurements, use its
registry manifest digest:

```sh
docker pull swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner@sha256:307f76e07bb3b26b4d71705f1aece75c77d5d68d401bc81f0d3684e69f358e20
```

The image supplies the engine, Control and adapter. Register the Compact
main pack, Q4 PLE table, MTP pack and tokenizer together as a local model.
GPUWorks mounts that directory read-only and the runner writes setup state
under `/data`. The [template guide](../inference-templates/qwen4-strata/README.md)
lists the tested weight revision and filenames. The YAML selects a local
model source ID and an image tag; use the documented weight revision and
image digest when reproducing the hardware run.

## Release and offline distribution

This image accompanies a manually imported template. Its build assembles
two pinned upstream layers and a Qwen4-specific layer directly as an OCI
layout. The runner matrix drives the system image catalog and its publishing
pipeline. This standalone recipe verifies its inputs in `build-qwen4-oci.sh`;
release maintainers publish the resulting image and sync its linux/amd64
archive to the offline drive. Use the canonical archive tag
`gpuworks/gpuworks-runner:cuda13.0-strata0.2.28-r1` and filename
`gpuworks-runner_cuda13.0-strata0.2.28-r1_linux-amd64.tar.gz`.
[Offline archive release procedure](../runner-images/README.md#sync-to-aliyun-drive-offline-archive-mandatory-after-publishing)

### Load the offline archive on a node

Copy the archive to the target compute node. In **Images → Add Custom
Image**, choose **Load from a compute node file**, select that node and enter
the absolute archive path. After the preview fills in the archive tag,
set **Image Reference** to the template's full SWR reference:

```text
swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:cuda13.0-strata0.2.28-r1
```

Set **Inference Engine** to `callable`, **Framework** to `cuda`,
**Framework Version** to `13.0` and **Host Architecture** to `amd64`,
then submit. The archive carries the short release tag. GPUWorks loads
the file into the node runtime under the registered SWR reference, so
the template can use the local image without contacting SWR.

If the SWR version is already registered, open that version's node
distribution, choose **Import from node file…** for the target node and
enter the archive path. Before deployment, verify that the **SWR version**
shows **Present** on that node. Repeat for each offline deployment node.

## Rebuild an OCI layout

From the GPUWorks checkout on Linux, use Bash, GNU tar/coreutils, gzip, jq,
curl and crane. Allow about 6 GiB of temporary space. Fetch the config and two
layer blobs by digest and the two release archives by name. The builder
checks all five SHA-256 sums before unpacking or creating the layout.

```bash
set -euo pipefail
inputs=$(mktemp -d)
base=ghcr.io/niko1221/strata
for digest in \
  356a8af36cf574f022b35a8b0e483c8362636b8178f0728e09286098bdf8eb83 \
  19d292854cf751169739546b2f3b4a832464be71f81500614c8736c2b78a23e3 \
  f9274d8308ce66265c0e030a7d761fd659cd4327ce3d5adcb44da1d6e3dd95c3
do
  crane blob "$base@sha256:$digest" > "$inputs/$digest"
done
release=https://github.com/Niko1221/Strata/releases/download/v0.2.28
for archive in strata-control-0.1.75.2-linux-x86_64.tar.gz \
               strata-q4-lite-0.1.75.1-linux-x86_64-cuda-cuda13.tar.gz
do
  curl -fLSs --retry 3 "$release/$archive" -o "$inputs/$archive"
done
build/strata-runner/build-qwen4-oci.sh "$inputs" ./qwen4-r1.oci
```

The builder prints the manifest digest for its output. Tar and config
serialization can produce a different digest from the original r1 image.
For a byte-identical mirror of r1, copy the tested OCI manifest and its blobs.
The [inference template](../inference-templates/qwen4-strata/README.md) documents
the model inputs and measured serving settings.
