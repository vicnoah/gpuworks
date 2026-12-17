"""Lazy import hooks for Ascend 910B (Atlas A2) DeepSeek-V4.1-Flash-1214 in vLLM-Ascend.

Provides opt-in (enabled by default) runtime adapters for Atlas A2 (Ascend 910B)
running ``quay.io/ascend/vllm-ascend:v0.34.0rc1`` on W4A8 DeepSeek-V4.1-Flash-1214:

1. ``GPUWORKS_ASCEND_A2_ENGRAM_ROTATED_GATE`` (default ``1``):
   Adds ``HardwareCapability.ENGRAM_ROTATED_GATE`` to the Atlas A2
   ``HardwareProfile`` so DeepSeek-V4.1-Flash-1214 uses the fused Triton
   rotated Engram gate kernel on 910B instead of the slower fallback path.

2. ``GPUWORKS_ASCEND_A2_HYBRID_ALLTOALL_PREFILL`` (default ``1``):
   Wraps ``_select_capacity_and_expert_density_moe_comm_method`` (and updates
   ``_MOE_COMM_SELECTORS``) so that when ``num_tokens > 256`` (configurable via
   ``GPUWORKS_ASCEND_A2_ALLTOALL_MIN_TOKENS``) and ``ep_world_size > 1`` and the
   upstream policy falls back to ``MoECommType.ALLGATHER``, prefill steps route
   through ``MoECommType.ALLTOALL`` while decode steps remain on
   ``MoECommType.ALLGATHER`` (compatible with ``multistream_overlap_shared_expert``).

3. ``GPUWORKS_ASCEND_A2_SYSV_SHM`` (default ``1``):
   Wraps ``vllm_ascend.models.deepseek_v41.engram.npu`` shared-memory allocation
   so ``dp_shared_memory: true`` transparently falls back to SysV SHM
   (``shmget(IPC_PRIVATE)`` + ``shmat`` + ``madvise(MADV_HUGEPAGE)`` +
   ``shmctl(IPC_RMID)``) when ``/dev/shm`` is smaller than 256 GiB or cannot fit
   the ~189 GiB INT8 Engram tables, while keeping POSIX ``/dev/shm`` whenever
   sufficient capacity is mounted.
"""

from __future__ import annotations

import ctypes
import dataclasses
import importlib.abc
import importlib.util
import logging
import mmap
import os
import sys
from multiprocessing import shared_memory as _stdlib_shared_memory
from types import MappingProxyType
from unittest.mock import patch

logger = logging.getLogger(__name__)

_HW_PROFILE_TARGET = "vllm_ascend.device.hardware_profile"
_FWD_CONTEXT_TARGET = "vllm_ascend.ascend_forward_context"
_ENGRAM_NPU_TARGET = "vllm_ascend.models.deepseek_v41.engram.npu"

_TARGETS = frozenset({_HW_PROFILE_TARGET, _FWD_CONTEXT_TARGET, _ENGRAM_NPU_TARGET})
_PATCHED_MODULES: set[str] = set()


def _env_enabled(name: str, default: bool = True) -> bool:
    raw = os.environ.get(name)
    if raw is None:
        return default
    return raw.strip().lower() not in ("0", "false", "no", "off", "")


def _alltoall_min_tokens() -> int:
    raw = os.environ.get("GPUWORKS_ASCEND_A2_ALLTOALL_MIN_TOKENS", "256").strip()
    try:
        return max(1, int(raw))
    except ValueError:
        return 256


class _SysVSharedMemory:
    """SysV SHM drop-in for multiprocessing.shared_memory.SharedMemory."""

    _IPC_PRIVATE = 0
    _IPC_CREAT = 0o1000
    _IPC_RMID = 0

    def __init__(self, *, name: str | None = None, create: bool = False, size: int = 0):
        self._libc = ctypes.CDLL("libc.so.6", use_errno=True)
        self._libc.shmget.argtypes = [ctypes.c_int, ctypes.c_size_t, ctypes.c_int]
        self._libc.shmget.restype = ctypes.c_int
        self._libc.shmat.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_int]
        self._libc.shmat.restype = ctypes.c_void_p
        self._libc.shmdt.argtypes = [ctypes.c_void_p]
        self._libc.shmdt.restype = ctypes.c_int
        self._libc.shmctl.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_void_p]
        self._libc.shmctl.restype = ctypes.c_int
        self._libc.madvise.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int]
        self._libc.madvise.restype = ctypes.c_int

        self._addr: int | None = None
        self.buf: memoryview | None = None

        if create:
            shmid = self._libc.shmget(self._IPC_PRIVATE, size, self._IPC_CREAT | 0o600)
            if shmid < 0:
                err = ctypes.get_errno()
                raise OSError(err, f"shmget(size={size}) failed: {os.strerror(err)}")
            self._shmid = shmid
            self.size = int(size)
            self.name = f"sysv:{shmid}:{self.size}"
        else:
            if name is None or not name.startswith("sysv:"):
                raise ValueError(f"Expected sysv:<shmid>:<size> name, got {name!r}")
            _, sid_s, sz_s = name.split(":")
            self._shmid = int(sid_s)
            self.size = int(sz_s)
            self.name = name

        addr = self._libc.shmat(self._shmid, None, 0)
        if addr == ctypes.c_void_p(-1).value:
            err = ctypes.get_errno()
            if create:
                self._libc.shmctl(self._shmid, self._IPC_RMID, None)
            raise OSError(err, f"shmat(shmid={self._shmid}) failed: {os.strerror(err)}")
        self._addr = addr
        self.buf = memoryview((ctypes.c_ubyte * self.size).from_address(addr)).cast("B")

    def madvise_hugepage(self, size: int) -> None:
        if self._addr is not None and hasattr(mmap, "MADV_HUGEPAGE"):
            rc = self._libc.madvise(ctypes.c_void_p(self._addr), size, mmap.MADV_HUGEPAGE)
            if rc != 0:
                logger.warning("madvise(MADV_HUGEPAGE) on SysV SHM returned rc=%d", rc)

    def unlink(self) -> None:
        if self._shmid >= 0:
            self._libc.shmctl(self._shmid, self._IPC_RMID, None)

    def close(self) -> None:
        if self.buf is not None:
            try:
                self.buf.release()
            except Exception:
                pass
            self.buf = None
        if self._addr is not None:
            self._libc.shmdt(ctypes.c_void_p(self._addr))
            self._addr = None


def _shm_capacity_bytes(path: str = "/dev/shm") -> tuple[int, int]:
    try:
        st = os.statvfs(path)
        return st.f_blocks * st.f_frsize, st.f_bavail * st.f_frsize
    except OSError:
        return 0, 0


class _SharedMemoryProxy:
    """Drop-in module proxy for ``multiprocessing.shared_memory`` in ``engram.npu``."""

    def __init__(self, orig_module, sysv_cls=_SysVSharedMemory, statvfs_fn=_shm_capacity_bytes):
        self._orig = orig_module
        self._sysv_cls = sysv_cls
        self._statvfs_fn = statvfs_fn

    def SharedMemory(self, name: str | None = None, create: bool = False, size: int = 0):
        if create:
            shm_total, shm_free = self._statvfs_fn("/dev/shm")
            if shm_total >= (256 << 30) and shm_free >= size + (1 << 30):
                return self._orig.SharedMemory(name=name, create=True, size=size)
            logger.info(
                "Using SysV SHM for Engram shared table (%d bytes; /dev/shm total=%d free=%d)",
                size,
                shm_total,
                shm_free,
            )
            return self._sysv_cls(create=True, size=size)

        if name is not None and name.startswith("sysv:"):
            return self._sysv_cls(name=name, create=False)

        with patch("multiprocessing.resource_tracker.register", lambda *args, **kwargs: None):
            return self._orig.SharedMemory(name=name, create=False)

    def __getattr__(self, attr: str):
        return getattr(self._orig, attr)


def patch_hardware_profile_module(mod) -> bool:
    """Grant ``HardwareCapability.ENGRAM_ROTATED_GATE`` on Atlas A2."""
    if not _env_enabled("GPUWORKS_ASCEND_A2_ENGRAM_ROTATED_GATE", True):
        return False
    profiles = getattr(mod, "_HARDWARE_PROFILES", None)
    device_type = getattr(mod, "AscendDeviceType", None)
    capability = getattr(mod, "HardwareCapability", None)
    if profiles is None or device_type is None or capability is None:
        return False
    a2_key = getattr(device_type, "A2", None)
    rot_gate = getattr(capability, "ENGRAM_ROTATED_GATE", None)
    if a2_key is None or rot_gate is None or a2_key not in profiles:
        return False
    a2_profile = profiles[a2_key]
    if rot_gate in a2_profile.capabilities:
        return True
    updated_a2 = dataclasses.replace(a2_profile, capabilities=a2_profile.capabilities | {rot_gate})
    updated_profiles = dict(profiles)
    updated_profiles[a2_key] = updated_a2
    mod._HARDWARE_PROFILES = MappingProxyType(updated_profiles)
    return True


def patch_forward_context_module(mod) -> bool:
    """Route A2 prefill steps (>256 tokens, EP>1) from ALLGATHER to ALLTOALL."""
    if not _env_enabled("GPUWORKS_ASCEND_A2_HYBRID_ALLTOALL_PREFILL", True):
        return False
    orig_fn = getattr(mod, "_select_capacity_and_expert_density_moe_comm_method", None)
    moe_comm_type = getattr(mod, "MoECommType", None)
    if orig_fn is None or moe_comm_type is None:
        return False
    if getattr(orig_fn, "_gpuworks_a2_hybrid_patched", False):
        return True

    allgather = getattr(moe_comm_type, "ALLGATHER", None)
    alltoall = getattr(moe_comm_type, "ALLTOALL", None)
    if allgather is None or alltoall is None:
        return False

    def _wrapped(
        num_tokens,
        vllm_config,
        mc2_tokens_capacity,
        is_draft_model=False,
        draft_moe_quant_type=None,
    ):
        if draft_moe_quant_type is None:
            result = orig_fn(num_tokens, vllm_config, mc2_tokens_capacity, is_draft_model)
        else:
            result = orig_fn(
                num_tokens,
                vllm_config,
                mc2_tokens_capacity,
                is_draft_model,
                draft_moe_quant_type,
            )
        if result == allgather and num_tokens is not None and num_tokens > _alltoall_min_tokens():
            parallel_cfg = vllm_config.parallel_config
            ep_world_size = parallel_cfg.world_size_across_dp // parallel_cfg.pipeline_parallel_size
            if ep_world_size > 1:
                return alltoall
        return result

    _wrapped._gpuworks_a2_hybrid_patched = True
    mod._select_capacity_and_expert_density_moe_comm_method = _wrapped

    selectors = getattr(mod, "_MOE_COMM_SELECTORS", None)
    policy_enum = getattr(mod, "MoECommPolicy", None)
    if isinstance(selectors, dict) and policy_enum is not None:
        cap_policy = getattr(policy_enum, "CAPACITY_AND_EXPERT_DENSITY", None)
        if cap_policy in selectors:
            selectors[cap_policy] = _wrapped
    return True


def patch_engram_npu_module(mod, sysv_cls=_SysVSharedMemory, statvfs_fn=_shm_capacity_bytes) -> bool:
    """Install SysV SHM fallback and hugepage dispatch on ``engram.npu``."""
    if not _env_enabled("GPUWORKS_ASCEND_A2_SYSV_SHM", True):
        return False
    orig_shm = getattr(mod, "shared_memory", _stdlib_shared_memory)
    if not isinstance(orig_shm, _SharedMemoryProxy):
        mod.shared_memory = _SharedMemoryProxy(orig_shm, sysv_cls=sysv_cls, statvfs_fn=statvfs_fn)

    orig_madvise = getattr(mod, "_madvise_hugepage", None)
    if orig_madvise is not None and not getattr(orig_madvise, "_gpuworks_sysv_patched", False):
        def _wrapped_madvise(shm, size: int) -> None:
            if hasattr(shm, "madvise_hugepage"):
                shm.madvise_hugepage(size)
                return
            orig_madvise(shm, size)

        _wrapped_madvise._gpuworks_sysv_patched = True
        mod._madvise_hugepage = _wrapped_madvise
    return True


def _apply_patch(fullname: str, module) -> None:
    if fullname in _PATCHED_MODULES:
        return
    if fullname == _HW_PROFILE_TARGET:
        if patch_hardware_profile_module(module):
            _PATCHED_MODULES.add(fullname)
    elif fullname == _FWD_CONTEXT_TARGET:
        if patch_forward_context_module(module):
            _PATCHED_MODULES.add(fullname)
    elif fullname == _ENGRAM_NPU_TARGET:
        if patch_engram_npu_module(module):
            _PATCHED_MODULES.add(fullname)


class _PatchingLoader(importlib.abc.Loader):
    def __init__(self, orig_loader, fullname: str):
        self._orig = orig_loader
        self._fullname = fullname

    def create_module(self, spec):
        if hasattr(self._orig, "create_module"):
            return self._orig.create_module(spec)
        return None

    def exec_module(self, module):
        self._orig.exec_module(module)
        _apply_patch(self._fullname, module)


class _Ascend910BFinder(importlib.abc.MetaPathFinder):
    def __init__(self):
        self._active: set[str] = set()

    def find_spec(self, fullname, path=None, target=None):
        if fullname not in _TARGETS or fullname in self._active:
            return None
        self._active.add(fullname)
        try:
            for finder in sys.meta_path:
                if finder is self:
                    continue
                find_spec = getattr(finder, "find_spec", None)
                if find_spec is None:
                    continue
                spec = find_spec(fullname, path, target)
                if spec is not None and spec.loader is not None:
                    spec.loader = _PatchingLoader(spec.loader, fullname)
                    return spec
        finally:
            self._active.discard(fullname)
        return None


def install() -> None:
    """Register lazy import hooks and patch any already-imported target modules."""
    if not any(isinstance(f, _Ascend910BFinder) for f in sys.meta_path):
        sys.meta_path.insert(0, _Ascend910BFinder())
    for name in _TARGETS:
        mod = sys.modules.get(name)
        if mod is not None:
            _apply_patch(name, mod)


install()
