# SPDX-License-Identifier: Apache-2.0
"""Install the Qwen4 DFlash2 taps in the tested vLLM package before engine start."""
import hashlib
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

FILES = (
    ("model_executor/models/config.py", "config.diff",
     "307e3633a8449cf0f401e976e3247a69504f9061be2eb7894b62b5af5e03848a",
     "568db3b2feab89b9b27b3aa29dd0742afb01959082cf1f07c15034226c1b8032"),
    ("models/qwen4_exp/nvidia/model.py", "model.diff",
     "7231086ca7f183da3806f30ffc9eb4f9e697c81e6471c206a715fcd2dd8a18cb",
     "fd15b646f527be29798ac3fcebd1f05607a39af1ae552f9222423d6d039b1e69"),
)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    package = Path(importlib.util.find_spec("vllm").origin).parent
    pending = []
    for relative, patch, original, patched in FILES:
        target = package / relative
        actual = digest(target)
        if actual == patched:
            continue
        if actual != original:
            raise SystemExit(f"Unsupported vLLM source {target}: SHA-256 {actual}")
        pending.append((target, Path(__file__).with_name(patch), patched))

    for target, patch, patched in pending:
        with tempfile.TemporaryDirectory(dir=target.parent) as tmp:
            candidate = Path(tmp) / target.name
            shutil.copy2(target, candidate)
            subprocess.run(["patch", "--batch", "--forward", "--fuzz=0",
                            str(candidate), str(patch)], check=True)
            if digest(candidate) != patched:
                raise SystemExit(f"Unexpected DFlash2 patch result for {target}")
            os.replace(candidate, target)


if __name__ == "__main__":
    main()
