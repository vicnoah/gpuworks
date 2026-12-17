# DeepSeek-V4.1-Flash-1214 Ascend 910B (Atlas A2) Runtime Asset

## Output

- `internal/server/inferencecatalog/seed/catalog/models/deepseek-ai/deepseek-v4.1-flash-1214/assets/dsv41-ascend-910b.tar.gz`

## Target Model & Specs

- Model: `deepseek-ai/deepseek-v4.1-flash-1214`
- Spec: `w4a8-vllm-ascend-910b-dp8-dspark`

The archive contains a single `sitecustomize.py` unpacked to
`/opt/gpuworks/dsv41-ascend-910b` and prepended to `PYTHONPATH` in the spec's
`pre_start_script` (preserving CANN's built-in `PYTHONPATH`). It installs three
lazy import hooks for `vllm-ascend v0.34.0rc1` on Atlas A2 (Ascend 910B):

1. `GPUWORKS_ASCEND_A2_ENGRAM_ROTATED_GATE` (default `1`): adds
   `HardwareCapability.ENGRAM_ROTATED_GATE` to Atlas A2's `HardwareProfile` to
   enable the fused Triton rotated Engram gate kernel.
2. `GPUWORKS_ASCEND_A2_HYBRID_ALLTOALL_PREFILL` (default `1`): routes A2 MoE
   prefill steps (`num_tokens > 256`, `ep_world_size > 1`) from `ALLGATHER` to
   `ALLTOALL` while keeping decode steps on `ALLGATHER` (compatible with
   `multistream_overlap_shared_expert: true`).
3. `GPUWORKS_ASCEND_A2_SYSV_SHM` (default `1`): falls back from POSIX
   `/dev/shm` to SysV shared memory (`shmget(IPC_PRIVATE)` + `shmat` +
   `madvise(MADV_HUGEPAGE)` + `shmctl(IPC_RMID)`) when `/dev/shm` is smaller
   than 256 GiB, so `dp_shared_memory: true` works even in containers with
   constrained `/dev/shm`.

## Rebuild & Check

```bash
python3 -B build/inference-templates/deepseek-v41-ascend-910b/build.py
python3 -B build/inference-templates/deepseek-v41-ascend-910b/build.py --check
python3 -B -m unittest discover -s build/inference-templates/deepseek-v41-ascend-910b -p 'test_*.py'
```

## Verification

- Verified on 2026-12-15 on single-node 8 × Ascend 910B3 (64 GiB HBM2e, full
  HCCS interconnect, aarch64) with image
  `quay.io/ascend/vllm-ascend@sha256:d1e08b0bf3d85124c20a253adfa9d8ff10754367c432fd1e8cfb27bd8a8e070e`
  (`v0.34.0rc1`, CANN `9.3.0.P257`, vLLM `0.34.0`) and ModelScope weights
  `gpuworks/DeepSeek-V4.1-Flash-1214-w4a8-Ascend`.
