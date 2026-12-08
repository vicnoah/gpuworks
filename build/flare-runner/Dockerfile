# gpuworks-runner:cuda13.2-flare<version>-rN
#
# The official Hyperflare release (NVIDIA/hyperflare-inference, Apache-2.0): the
# native `flare` server, unchanged, on Ubuntu 24.04 (glibc 2.39, which the
# release binary needs). Flare carries no CUDA libraries of its own; it loads the
# host driver's libcuda.so.1, so the image holds the binary and its notices only.
# The published image is assembled with crane (see README.md); this Dockerfile
# builds the same layout with `docker build` for local tests.
ARG BASE=ubuntu:24.04
FROM ${BASE}
ARG FLARE_VERSION=0.5.3
ARG FLARE_SHA256=295b73363cb186a64b1440c20dc3377620a96b135fd320db3a4ed961c61b198f
ADD --checksum=sha256:${FLARE_SHA256} \
    https://github.com/NVIDIA/hyperflare-inference/releases/download/v${FLARE_VERSION}/flare-linux-amd64.tgz /tmp/flare.tgz
RUN tar -xzf /tmp/flare.tgz -C /tmp \
    && install -Dm755 /tmp/flare/flare /usr/local/bin/flare \
    && mkdir -p /usr/share/doc/flare \
    && cp -r /tmp/flare/LICENSE /tmp/flare/NOTICE /tmp/flare/THIRD_PARTY_NOTICES.md \
       /tmp/flare/licenses /tmp/flare/third_party /usr/share/doc/flare/ \
    && rm -rf /tmp/flare /tmp/flare.tgz
# The platform probes /health and supervises the process; Flare keeps its trust
# store and caches under $HOME.
ENV HOME=/root
LABEL ai.gpuworks.runner.engine=callable \
      ai.gpuworks.runner.framework=flare \
      ai.gpuworks.runner.backend=cuda13.2
ENTRYPOINT ["/usr/local/bin/flare"]
CMD ["--help"]
