# gpuworks-runner:cuda13.0-strata<version>-rN
#
# The official Strata image (Terminal + prebuilt CUDA 13 engine, MIT) with the
# GPUWorks callable adapter as its entrypoint. Nothing of Strata is rebuilt.
ARG STRATA_BASE=ghcr.io/niko1221/strata:0.2.24-cuda13
FROM ${STRATA_BASE}

# The platform probes /health itself and supervises the process.
HEALTHCHECK NONE
# The base points HOME at /data/home, which exists only once its entrypoint has
# run; tools that write to $HOME before that (a shell's rc file) fail. Strata
# keeps its own state under XDG_STATE_HOME / XDG_CONFIG_HOME / STRATA_INSTALL_DIR
# (all still under /data), so HOME can be the usual one.
ENV HOME=/root
COPY gpuworks-entrypoint.sh gpuworks-ram-tier.py /opt/strata/
RUN chmod 0755 /opt/strata/gpuworks-entrypoint.sh
LABEL ai.gpuworks.runner.engine=callable \
      ai.gpuworks.runner.framework=strata \
      ai.gpuworks.runner.backend=cuda13.0
ENTRYPOINT ["/opt/strata/gpuworks-entrypoint.sh"]
