# gpuworks-runner:cuda12.8-qwen4fast<version>-rN
#
# The official qwen4_fast release binaries (https://github.com/chenwainuo/qwen4_fast,
# Apache-2.0), unchanged, on the CUDA 12.8 runtime they are built against, with
# the project's OpenAI-compatible server (tools/serve.py and its chat page) and
# the 12 GB expert profile from the release commit. Nothing is rebuilt.
ARG CUDA_BASE=nvidia/cuda:12.8.1-runtime-ubuntu24.04
FROM ${CUDA_BASE}

ARG QWEN4FAST_VERSION=0.4.0
ARG QWEN4FAST_COMMIT=a44fa901c0f0b97e86931e35d5fd399c8128d4fd
ARG QWEN4FAST_SHA256=d14bd7057ff3693ad63fc10732348a2e4acee0b5cc0bd71373ffd2b21e5e0193
ARG SERVE_SHA256=9efe4fe8312cd604290a1ab8606cba1649fb4e7a6f3d2dfad56584f75e293f28
ARG CHAT_UI_SHA256=2740be03a883ffad8c9be567bb74f21f06d3258b3cec19d6766a342ee1a83c08
ARG PROFILE_SHA256=0d511b8a70d248bbc5f96c523902d926d18b1b21037bef8e37a4bfd8f496d9ed
ARG LICENSE_SHA256=67db9df34157f3ce8e75bbbec104a4f52d746836657610d7892ae2a206b54d31

# The release archive holds the two engines: qwen4_fast (Blackwell sm_120a,
# NVFP4/MXFP6 pack) and qwen4_fast_iq (sm_86/sm_89/sm_120, GGUF I-quant packs).
# They link cudart, cuBLAS and cuBLASLt 12, which the runtime base carries.
# serve.py finds the engines in the parent of its own directory and needs only
# tokenizers and jinja2 besides the standard library.
RUN set -eu; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl python3 python3-venv libgomp1; \
    mkdir -p /opt/qwen4_fast/tools /opt/qwen4_fast/profiles; \
    curl -fsSLo /tmp/q4f.tgz \
        "https://github.com/chenwainuo/qwen4_fast/releases/download/v${QWEN4FAST_VERSION}/qwen4_fast-linux-x86_64.tar.gz"; \
    echo "${QWEN4FAST_SHA256}  /tmp/q4f.tgz" | sha256sum -c -; \
    tar -xzf /tmp/q4f.tgz -C /opt/qwen4_fast; \
    rm /tmp/q4f.tgz; \
    raw="https://raw.githubusercontent.com/chenwainuo/qwen4_fast/${QWEN4FAST_COMMIT}"; \
    curl -fsSLo /opt/qwen4_fast/tools/serve.py "$raw/tools/serve.py"; \
    curl -fsSLo /opt/qwen4_fast/tools/chat_ui.html "$raw/tools/chat_ui.html"; \
    curl -fsSLo /opt/qwen4_fast/profiles/expert_profile_q4ep.bin "$raw/profiles/expert_profile_q4ep.bin"; \
    curl -fsSLo /opt/qwen4_fast/LICENSE "$raw/LICENSE"; \
    printf '%s  %s\n' \
        "${SERVE_SHA256}" /opt/qwen4_fast/tools/serve.py \
        "${CHAT_UI_SHA256}" /opt/qwen4_fast/tools/chat_ui.html \
        "${PROFILE_SHA256}" /opt/qwen4_fast/profiles/expert_profile_q4ep.bin \
        "${LICENSE_SHA256}" /opt/qwen4_fast/LICENSE | sha256sum -c -; \
    chmod 0755 /opt/qwen4_fast/qwen4_fast /opt/qwen4_fast/qwen4_fast_iq; \
    python3 -m venv /opt/qwen4_fast/.venv; \
    /opt/qwen4_fast/.venv/bin/pip install --no-cache-dir "tokenizers==0.22.1" "jinja2==3.1.6"; \
    apt-get purge -y curl; apt-get autoremove -y; \
    rm -rf /var/lib/apt/lists/*

# The platform probes /health itself and supervises the process.
HEALTHCHECK NONE
ENV PYTHONUNBUFFERED=1 \
    PATH=/opt/qwen4_fast/.venv/bin:/opt/qwen4_fast:$PATH
LABEL ai.gpuworks.runner.engine=callable \
      ai.gpuworks.runner.framework=qwen4fast \
      ai.gpuworks.runner.backend=cuda12.8 \
      org.opencontainers.image.source=https://github.com/chenwainuo/qwen4_fast \
      org.opencontainers.image.version=v0.4.0 \
      org.opencontainers.image.revision=a44fa901c0f0b97e86931e35d5fd399c8128d4fd
ENTRYPOINT ["/opt/qwen4_fast/.venv/bin/python3", "/opt/qwen4_fast/tools/serve.py"]
