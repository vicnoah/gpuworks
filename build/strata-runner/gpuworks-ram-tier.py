"""Size the host-RAM expert tier of a Strata run config to the node.

Usage: gpuworks-ram-tier.py CONFIG MODE
  MODE  auto     raise the config's --ram-experts-gb to what this node can hold
        setup    leave setup's value
        N        use N GiB

Only the Hy4-Flash engine (strata-hy4) is touched. Its setup plans the RAM tier
from an estimate of how many experts the card holds; the engine places fewer on
the card than that estimate, and every expert left over by a RAM budget that is
too small is read from the SSD on each use (O_DIRECT, past the page cache). On
an RTX 4090 48 GB with 376 GB of RAM, setup's 15.73 GB left 12.55 GB of SQ-64's
experts on the SSD and decoded 13-19 tok/s; a 32 GiB budget kept them all in
RAM and decoded 48-55 tok/s.

auto takes the memory this container may still use (the smaller of the kernel's
MemAvailable and the cgroup limit less the cgroup's anonymous memory), keeps a
reserve (8 GiB or a tenth, whichever is more), caps it at the size of the model
pack (the engine never holds more experts than the pack has), and only ever
raises setup's value. A config in an SSD mode (--ssd-experts) is left alone.

The paths it reads can be moved for tests: GPUWORKS_MEMINFO, GPUWORKS_CGROUP_ROOT.
"""
import json
import os
import sys

GIB = 1 << 30


def read(path):
    try:
        with open(path, encoding="ascii") as f:
            return f.read().strip()
    except OSError:
        return None


def mem_available():
    for line in (read(os.environ.get("GPUWORKS_MEMINFO", "/proc/meminfo")) or "").splitlines():
        if line.startswith("MemAvailable:"):
            return int(line.split()[1]) * 1024
    return None


def cgroup_room():
    """The cgroup limit less the cgroup's anonymous memory, or None without a limit."""
    root = os.environ.get("GPUWORKS_CGROUP_ROOT", "/sys/fs/cgroup")
    limit = read(os.path.join(root, "memory.max"))
    stat_path, anon_keys = os.path.join(root, "memory.stat"), ("anon",)
    if limit is None:
        limit = read(os.path.join(root, "memory", "memory.limit_in_bytes"))
        stat_path, anon_keys = os.path.join(root, "memory", "memory.stat"), ("total_rss", "rss")
    if limit is None or limit == "max" or not limit.isdigit() or int(limit) >= 1 << 60:
        return None
    anon = 0
    stats = dict(line.split()[:2] for line in (read(stat_path) or "").splitlines() if len(line.split()) >= 2)
    for key in anon_keys:
        if key in stats and stats[key].isdigit():
            anon = int(stats[key])
            break
    return max(0, int(limit) - anon)


def flag_value(args, name):
    return args[args.index(name) + 1] if name in args and args.index(name) + 1 < len(args) else None


def main():
    path, mode = sys.argv[1], sys.argv[2]
    with open(path, encoding="utf-8-sig") as f:
        cfg = json.load(f)
    args = [str(a) for a in cfg.get("args") or []]
    if "hy4" not in str(cfg.get("arch", "")).lower() and "strata-hy4" not in str(cfg.get("exe", "")):
        return
    planned = flag_value(args, "--ram-experts-gb")
    if mode == "setup" or planned is None or "--ssd-experts" in args:
        return
    try:
        planned_gib = float(planned)
    except ValueError:
        return
    if mode == "auto":
        room = [v for v in (mem_available(), cgroup_room()) if v is not None]
        if not room:
            return
        usable = min(room) - max(8 * GIB, min(room) // 10)
        native = flag_value(args, "--native")
        try:
            pack = os.path.getsize(native) if native else None
        except OSError:
            pack = None
        target = usable / GIB if pack is None else min(usable, pack) / GIB
        target = float(int(target))
        if target <= planned_gib:
            print(f"gpuworks-entrypoint: RAM tier for experts: setup's {planned_gib:g} GiB kept "
                  f"(this node has room for {max(target, 0):g} GiB)")
            return
        why = f"room for {target:g} GiB on this node, setup planned {planned_gib:g}"
    else:
        try:
            target = float(mode)
        except ValueError:
            sys.exit(f"gpuworks-entrypoint: --ram-experts-gb {mode} is not a number of GiB, auto or setup")
        why = "--ram-experts-gb from the arguments"
    value = f"{target:g}"
    for key in ("args", "args_written"):
        lst = cfg.get(key)
        if isinstance(lst, list) and "--ram-experts-gb" in lst:
            at = lst.index("--ram-experts-gb")
            if at + 1 < len(lst):
                lst[at + 1] = value
    with open(path, "w", encoding="utf-8") as f:
        json.dump(cfg, f, indent=2)
    print(f"gpuworks-entrypoint: RAM tier for experts: {value} GiB ({why})")


if __name__ == "__main__":
    main()
