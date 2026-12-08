# gpuworks-runner:cuda13.0-basalt<version>-rN
#
# The official Basalt release archive (https://github.com/jesdga95/basalt, MIT),
# unchanged, on the CUDA 13.0 runtime it is built against, with the server's
# Python environment installed where `bin/basalt serve` looks for it. Nothing of
# Basalt is rebuilt.
ARG CUDA_BASE=nvidia/cuda:13.0.3-runtime-ubuntu24.04
FROM ${CUDA_BASE}

ARG BASALT_VERSION=0.7.0
ARG BASALT_SHA256=a07e227d5be05c4e0e59750330c953efa47d6c3b12efec49c21762f5fed00c80

# The archive holds no CUDA libraries and no Python environment: the base
# carries cudart and cuBLAS, the only CUDA libraries the engine links, and the
# venv goes to <install root>/.venv, which `basalt serve` execs.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl python3 python3-venv \
    && curl -fsSLo /tmp/basalt.tgz \
        "https://github.com/jesdga95/basalt/releases/download/v${BASALT_VERSION}/basalt-v${BASALT_VERSION}-linux-x64.tar.gz" \
    && echo "${BASALT_SHA256}  /tmp/basalt.tgz" | sha256sum -c - \
    && mkdir -p /opt/basalt \
    && tar -xzf /tmp/basalt.tgz -C /opt/basalt --strip-components=1 \
    && rm /tmp/basalt.tgz \
    && python3 -m venv /opt/basalt/.venv \
    && /opt/basalt/.venv/bin/pip install --no-cache-dir -r /opt/basalt/requirements.txt \
    && apt-get purge -y curl && apt-get autoremove -y \
    && rm -rf /var/lib/apt/lists/*

# The platform probes /health itself and supervises the process. The server
# keeps its engine log per model under $HOME/.cache/basalt.
HEALTHCHECK NONE
ENV HOME=/root \
    PYTHONUNBUFFERED=1 \
    PATH=/opt/basalt/bin:$PATH
LABEL ai.gpuworks.runner.engine=callable \
      ai.gpuworks.runner.framework=basalt \
      ai.gpuworks.runner.backend=cuda13.0 \
      org.opencontainers.image.source=https://github.com/jesdga95/basalt \
      org.opencontainers.image.version=v0.7.0
ENTRYPOINT ["/opt/basalt/bin/basalt", "serve"]
