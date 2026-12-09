#!/usr/bin/env python3
"""Rebuild the offline Qwen4 DFlash2 pre-start asset. Prints its SHA-256 and size."""
import gzip
import hashlib
import io
from pathlib import Path
import tarfile

HERE = Path(__file__).resolve().parent
ASSET = (HERE.parents[2] / "internal/server/inferencecatalog/seed/catalog/models/qwen"
         / "qwen4-35b-a3b/assets/qwen4-vllm-dflash2.tar.gz")
UPSTREAM = ("https://github.com/tonyd2wild/Qwen4-35B-A3B-RTX3090/tree/"
            "2cab4a319078d730eb09f601e558484822339f45")


def main():
    # Normalize checkout line endings so Windows and Linux produce the same asset.
    source = (HERE / "qwen4_dflash2_taps.patch").read_text(encoding="utf-8").encode()
    header, config, model = source.split(b"--- a/")
    provenance = header + f"# Source: {UPSTREAM}\n".encode()
    entries = {
        "apply.py": (HERE / "apply.py").read_text(encoding="utf-8").encode(),
        "config.diff": provenance + b"--- a/" + config,
        "model.diff": provenance + b"--- a/" + model,
    }
    blob = io.BytesIO()
    with gzip.GzipFile(fileobj=blob, mode="wb", mtime=0, compresslevel=9) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tar:
            for name, data in entries.items():
                member = tarfile.TarInfo(name)
                member.mode, member.size = 0o644, len(data)
                tar.addfile(member, io.BytesIO(data))
    data = blob.getvalue()
    ASSET.parent.mkdir(parents=True, exist_ok=True)
    ASSET.write_bytes(data)
    print(f"{hashlib.sha256(data).hexdigest()}  {len(data)} bytes  {ASSET.name}")


if __name__ == "__main__":
    main()
