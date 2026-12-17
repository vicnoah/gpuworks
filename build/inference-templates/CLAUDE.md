# 推理模板的资产配方与导入包

本目录遵循根目录规约。内置推理模板本身在 `internal/server/inferencecatalog/seed/catalog/models/<组织>/<模型>/`，格式见 [推理目录规范](../../docs/reference/inference-catalog-spec.md)。这里的子目录分两类：

- **资产配方**：用仓库里的源码和补丁，重新构建某个内置模板 `assets/` 下的一个小文件（如 `glm53-910b`、`mineru`）。
- **可选导入包或模板**：不进内置目录，用户在“推理模板 → 导入”上传，例如 `kunlun-p800` 构建一个导入包，`qwen4-strata` 是一份可直接导入的模板。

## 目录里放什么

- **每个目录必须有 `README.md`**，写清四件事：
  - 产出什么：资产配方写构建出的文件在模板里的路径，导入包写导入的文件；
  - 给哪个模型的哪些 spec 用；
  - 怎么重新构建或导入；
  - 在什么硬件上、用哪个镜像、哪天验证过（不写机器地址）。
- **只放源码、补丁、模板和说明**：后缀限于 `.py .sh .patch .md .txt .json .yaml .yml`，单个文件不超过 256 KiB，由 `test_layout.py` 守护。没有 README 的老目录由架构预算 `template_recipes_without_readme` 计数，只减不增。
- **不放的东西**：
  - 构建产物：资产配方的产物写到模板的 `assets/` 下，导入包构建到仓库之外；
  - 权重、镜像、wheel；
  - 截图、示例输出；
  - 压测脚本和压测结果。

  验证证据写在 PR 描述里。
- **构建可重现**：同样的输入产出逐字节相同的文件（固定 mtime、文件顺序和 gzip 头）。资产配方提交前确认产物和已提交的资产一致。
- **配方有测试时，接进 Makefile 的 `test-inference-template-assets`**，CI 会跑它。

## 模板 spec

- 字段只用规范里有的。模板 YAML 严格解码，规范没有的键在导入时被拒。确实需要新字段时：
  1. 改 `internal/server/inferencecatalog` 的类型；
  2. 改上面那份规范；
  3. 再在模板里使用。
- `assets/` 只放随包分发的小文件。镜像、权重、框架库和 venv 不进 assets（规范 `assets[]` 一节），大小上限由导入校验强制。
- 内置模板的镜像必须能从公网直接拉取，runner 镜像要符合 tag 文法，见根目录规约。换掉内置模板正在用的镜像前，要先在真机上做一次部署和对话。

## 评测与压测

主仓库只收产品评测功能的代码，也就是评测负载、`gpuworks-agent bench`，口径遵循 [评测信息与报告规范](../../docs/dev/benchmark-reporting-standard.md)。一次性的压测脚本和它的结果不进主仓库。
