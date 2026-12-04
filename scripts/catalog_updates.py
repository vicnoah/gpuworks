#!/usr/bin/env python3
"""Build the complete official catalog and import packages for changed models."""

import argparse
import hashlib
import json
import re
import shutil
import subprocess
import tempfile
from pathlib import Path, PurePosixPath

import yaml


CATALOG = Path("internal/server/inferencecatalog/seed/catalog")
MODELS = CATALOG / "models"


def git(source: Path, *args: str) -> bytes:
    return subprocess.check_output(["git", "-C", str(source), *args])


def changed_models(source: Path, base: str) -> tuple[list[str], list[str], bool]:
    files = git(source, "diff", "--name-only", "-z", base, "HEAD", "--", MODELS.as_posix())
    paths = [path.decode() for path in files.split(b"\0") if path]
    model_root = source / MODELS
    updated = set()
    removed = set()
    for path in paths:
        relative = PurePosixPath(path).relative_to(MODELS.as_posix())
        parts = relative.parts
        for depth in range(len(parts) - 1, 0, -1):
            model_id = PurePosixPath(*parts[:depth]).as_posix()
            if (model_root / model_id / "model.yaml").is_file():
                updated.add(model_id)
                break
        else:
            if parts[-1] == "model.yaml":
                removed.add(PurePosixPath(*parts[:-1]).as_posix())
    return sorted(updated), sorted(removed - updated), bool(paths)


def command(*args: str) -> tuple[bool, str]:
    result = subprocess.run(args, capture_output=True, text=True, check=False)
    return result.returncode == 0, (result.stderr or result.stdout).strip()


def package_name(model_id: str) -> str:
    slug = re.sub(r"[^a-zA-Z0-9._-]", "-", model_id.replace("/", "--"))
    suffix = hashlib.sha256(model_id.encode()).hexdigest()[:8]
    return f"{slug}-{suffix}.gpuworks-catalog.tar.gz"


def catalog_models(source: Path) -> dict[str, dict]:
    models = {}
    for model_file in (source / MODELS).rglob("model.yaml"):
        model_id = model_file.parent.relative_to(source / MODELS).as_posix()
        model = yaml.safe_load(model_file.read_text(encoding="utf-8"))
        if model.get("model_id", "").lower() != model_id.lower():
            raise ValueError(f"model_id does not match directory: {model_file}")
        models[model_id] = model
    return models


def dependencies(model_id: str, models: dict[str, dict]) -> set[str]:
    found = set()
    pending = [model_id]
    while pending:
        current = pending.pop()
        if current in found:
            continue
        found.add(current)
        for spec in models.get(current, {}).get("specs", []):
            pending.extend(component["model_id"].lower() for component in spec.get("components", [])
                           if component.get("model_id"))
    return found


def package_roots(updated: list[str], models: dict[str, dict]) -> tuple[list[str], list[str]]:
    roots = {model_id for model_id in updated if models[model_id].get("specs")}
    component_only = [model_id for model_id in updated if not models[model_id].get("specs")]
    for component in component_only:
        for model_id, model in models.items():
            if model.get("specs") and component in dependencies(model_id, models):
                roots.add(model_id)
    return sorted(roots), component_only


def build_model(source: Path, model_id: str, includes: set[str], published_at: str, packer: Path,
                checker: Path, output: Path) -> dict[str, str]:
    name = package_name(model_id)
    with tempfile.TemporaryDirectory(prefix="catalog-model-") as temp_name:
        root = Path(temp_name) / "catalog"
        for included in sorted(includes):
            target = root / "models" / included
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copytree(source / MODELS / included, target, symlinks=True)
        shutil.copyfile(source / CATALOG / "manifest.yaml", root / "manifest.yaml")
        archive = Path(temp_name) / name
        valid, reason = command(str(packer), "-source", str(root), "-out", str(archive),
                                "-published-at", published_at)
        if not valid:
            return {"model_id": model_id, "status": "invalid_upstream", "reason": reason}
        compatible, reason = command(str(checker), "-check", str(archive))
        folder = "packages" if compatible else "requires-app-upgrade"
        destination = output / folder / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(archive, destination)
        result = {"model_id": model_id, "status": "compatible" if compatible else "requires_app_upgrade",
                  "package": f"{folder}/{name}", "includes": sorted(includes),
                  "sha256": hashlib.sha256(archive.read_bytes()).hexdigest()}
        if not compatible:
            result["reason"] = reason
        return result


def build_official_catalog(source: Path, published_at: str, packer: Path,
                           checker: Path, output: Path) -> dict:
    commit = git(source, "rev-parse", "HEAD").decode().strip()
    name = f"official-full-{commit[:12]}.gpuworks-catalog.tar.gz"
    with tempfile.TemporaryDirectory(prefix="catalog-official-") as temp_name:
        root = Path(temp_name) / "catalog"
        shutil.copytree(source / CATALOG, root, symlinks=True)
        archive = Path(temp_name) / name
        valid, reason = command(str(packer), "-source", str(root), "-out", str(archive),
                                "-published-at", published_at)
        if not valid:
            raise RuntimeError(f"cannot build the complete official catalog: {reason}")
        compatible, reason = command(str(checker), "-check-official", str(archive))
        if not compatible:
            raise RuntimeError(f"current app cannot read the official catalog: {reason}")
        skipped = [{"model_id": item["ModelID"], "spec": item["Spec"],
                    "reason": item["Reason"]} for item in (json.loads(reason) or [])]
        manifest = yaml.safe_load((root / "manifest.yaml").read_text(encoding="utf-8"))
        destination = output / name
        shutil.copyfile(archive, destination)
        return {"package": name, "models": manifest["models"], "specs": manifest["specs"],
                "skipped": skipped,
                "sha256": hashlib.sha256(archive.read_bytes()).hexdigest()}


def write_report(output: Path, metadata: dict) -> None:
    labels = {"compatible": "可由当前应用导入", "requires_app_upgrade": "需要升级应用",
              "invalid_upstream": "上游包校验失败"}
    official = metadata["official_catalog"]
    lines = ["# GPUWorks 模型模板更新", "",
             f"上游提交：`{metadata['upstream_commit']}`",
             f"比较起点：`{metadata['base_commit']}`",
             f"当前应用提交：`{metadata['app_commit']}`", "",
             "## 完整官方目录包", "",
             f"文件：`{official['package']}`（{official['models']} 个模型、{official['specs']} 个配置）", "",
             "在“设置 → 版本与更新 → 上传官方目录包”使用。此入口会同步整套官方目录，",
             "未包含在包内的旧官方模型会被移除；用户自定义模板会保留。",
             "不要把单模型包上传到这个入口。", "",
             "## 单模型增量包", "",
             "`packages/` 中的文件通过了当前应用版本的严格导入格式校验，可在“推理模板 → 导入模板”上传。",
             "`requires-app-upgrade/` 中的文件只通过最新上游版本校验，当前应用不能直接导入。",
             "通过“导入模板”上传的模型会成为用户模板。本工作流不会更新正在运行的 GPUWorks，",
             "也不验证镜像或模型权重能否实际启动。", "",
             "| 模型 | 状态 | 文件 |", "| --- | --- | --- |"]
    if official["skipped"]:
        skipped_lines = ["当前应用版本会跳过完整包中的以下配置，升级应用后可重新上传：", ""]
        for item in official["skipped"]:
            target = f"{item['model_id']}/{item['spec']}" if item["spec"] else item["model_id"]
            skipped_lines.append(f"- `{target}`：{item['reason']}")
        lines[lines.index("## 单模型增量包"):lines.index("## 单模型增量包")] = skipped_lines + [""]
    for item in metadata["models"]:
        lines.append(f"| `{item['model_id']}` | {labels[item['status']]} | `{item.get('package', '-')}` |")
        if len(item.get("includes", [])) > 1:
            lines.append(f"\n`{item['model_id']}` 的包还包含运行组件：{', '.join(item['includes'])}\n")
        if "reason" in item:
            lines.append(f"\n`{item['model_id']}`：{item['reason']}\n")
    if metadata["component_only"]:
        lines.extend(["", "作为运行组件随其主模型打包的更新：",
                      *[f"- `{model}`" for model in metadata["component_only"]]])
    if metadata["removed_models"]:
        lines.extend(["", "上游已删除的模型（需要人工检查本地模板）：",
                      *[f"- `{model}`" for model in metadata["removed_models"]]])
    (output / "README.md").write_text("\n".join(lines) + "\n", encoding="utf-8")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--base", required=True)
    parser.add_argument("--app-commit", required=True)
    parser.add_argument("--packer", type=Path, required=True)
    parser.add_argument("--compat-checker", type=Path, required=True)
    parser.add_argument("--published-at", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    source = args.source.resolve()
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    updated, removed, changed = changed_models(source, args.base)
    source_models = catalog_models(source)
    roots, component_only = package_roots(updated, source_models)
    models = [build_model(source, model, dependencies(model, source_models), args.published_at,
                          args.packer, args.compat_checker, output) for model in roots]
    official = build_official_catalog(source, args.published_at, args.packer,
                                      args.compat_checker, output)
    metadata = {"changed": changed, "base_commit": args.base,
                "upstream_commit": git(source, "rev-parse", "HEAD").decode().strip(),
                "app_commit": args.app_commit, "published_at": args.published_at,
                "official_catalog": official, "models": models,
                "component_only": component_only, "removed_models": removed}
    (output / "metadata.json").write_text(json.dumps(metadata, ensure_ascii=False, indent=2) + "\n",
                                          encoding="utf-8")
    write_report(output, metadata)
    print(json.dumps({"changed": changed, "models": len(models), "removed": len(removed),
                      "official_models": official["models"]}))


if __name__ == "__main__":
    main()
