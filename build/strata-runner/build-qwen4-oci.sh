#!/usr/bin/env bash
# Assemble a linux/amd64 OCI layout from the verified release inputs.
set -euo pipefail
if [[ $# != 2 ]]; then
    echo "usage: $0 INPUT_DIRECTORY NEW_OCI_DIRECTORY" >&2
    exit 2
fi
inputs=$(realpath "$1")
output=$(realpath -m "$2")
adapter=$(dirname "$(realpath "$0")")
base=f39099f531b2ee7be4f441a8db774a31dad02d5ab84b71de331f82128d402951
base_config=356a8af36cf574f022b35a8b0e483c8362636b8178f0728e09286098bdf8eb83
os=19d292854cf751169739546b2f3b4a832464be71f81500614c8736c2b78a23e3
support=f9274d8308ce66265c0e030a7d761fd659cd4327ce3d5adcb44da1d6e3dd95c3
control=strata-control-0.1.75.2-linux-x86_64.tar.gz
engine=strata-q4-lite-0.1.75.1-linux-x86_64-cuda-cuda13.tar.gz
tag=swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:cuda13.0-strata0.2.28-r1
cd "$inputs"
sha256sum -c - <<EOF
$base_config  $base_config
$os  $os
$support  $support
f642c09664d6fc4fb8cfea597d933537c5cfc0626ac410881b36f1399ae4998b  $control
61fd7f1596f36665f614ce73c51a9f1321acf59e2cd968e5e1ec03e9c23a7719  $engine
EOF

# Create beside the destination so publishing the completed layout is a rename.
[[ ! -e "$output" ]]
work=$(mktemp -d "$(dirname "$output")/.qwen4-oci.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
root=$work/root/opt/strata
component=$root/components/shapes/q4_lite/engine/qwen4-cuda13
layout=$work/layout
blobs=$layout/blobs/sha256
mkdir -p "$root/qwen4-control" "$component" "$blobs"
tar -xzf "$control" -C "$root/qwen4-control"
tar -xzf "$engine" -C "$component"
test -x "$root/qwen4-control/bin/strata"
test -x "$component/strata-q4-lite"
install -m 0755 "$adapter/gpuworks-entrypoint.sh" "$root/"
install -m 0644 "$adapter/gpuworks-ram-tier.py" "$root/"

# Preserve the base layers verbatim, including their OCI whiteouts.
cp "$os" "$support" "$blobs/"
tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner \
    -cf "$work/adapter.tar" -C "$work/root" opt
sha() { sha256sum "$1" | cut -d' ' -f1; }
diff_id=$(sha "$work/adapter.tar")
gzip -n -2 -c "$work/adapter.tar" > "$work/adapter.gz"
layer=$(sha "$work/adapter.gz")
mv "$work/adapter.gz" "$blobs/$layer"

jq -c --arg diff "sha256:$diff_id" --arg base "sha256:$base" '
    .rootfs.diff_ids = (.rootfs.diff_ids[:2] + [$diff]) |
    .history = ([.history[] | select(.empty_layer != true)][:2] +
                [{"created_by":"GPUWorks Strata Qwen4 runner adapter"}]) |
    .config.Entrypoint = ["/opt/strata/gpuworks-entrypoint.sh"] |
    del(.config.Cmd, .config.Healthcheck) |
    .config.Env = ([.config.Env[] | select(startswith("HOME=") or startswith("GPUWORKS_STRATA_HOME=") | not)] +
                   ["HOME=/root","GPUWORKS_STRATA_HOME=/opt/strata/qwen4-control"]) |
    .config.Labels += {"ai.gpuworks.runner.engine":"callable","ai.gpuworks.runner.framework":"strata",
                       "ai.gpuworks.runner.backend":"cuda13.0","ai.gpuworks.strata.control":"0.1.75.2",
                       "ai.gpuworks.strata.qwen4-engine":"0.1.75.1","ai.gpuworks.strata.upstream-manifest":$base,
                       "com.strata.engine":"0.1.75.1-q4-lite-linux-x86_64-cuda-cuda13",
                       "org.opencontainers.image.description":"GPUWorks callable runner for Strata Qwen4-35B-A3B"}
' "$base_config" > "$work/config.json"
config=$(sha "$work/config.json")
mv "$work/config.json" "$blobs/$config"
descriptor() {
    jq -cn --arg type "application/vnd.oci.image.$1" --arg digest "sha256:$2" \
        --argjson size "$(stat -c %s "$blobs/$2")" '{mediaType:$type,digest:$digest,size:$size}'
}
{
    descriptor config.v1+json "$config"
    for digest in "$os" "$support" "$layer"; do descriptor layer.v1.tar+gzip "$digest"; done
} | jq -cs '{schemaVersion:2,mediaType:"application/vnd.oci.image.manifest.v1+json",config:.[0],layers:.[1:]}' > "$work/manifest.json"
manifest=$(sha "$work/manifest.json")
mv "$work/manifest.json" "$blobs/$manifest"
descriptor manifest.v1+json "$manifest" | jq -c --arg ref "$tag" \
    '{schemaVersion:2,manifests:[. + {platform:{os:"linux",architecture:"amd64"},annotations:{"org.opencontainers.image.ref.name":$ref}}]}' > "$layout/index.json"
echo '{"imageLayoutVersion":"1.0.0"}' > "$layout/oci-layout"
mv -T "$layout" "$output"
echo "$tag sha256:$manifest"
