# ADR 0130: Built-in Templates Use the Official Runner by Default; A Model's Day-0 Image May Be an Exception, but It Must Be Registered and Pinned, and the Spec Moves Once an Official Tier Ships a Release

Date: 2026-12-07 · Status: Proposed (GWKS-474); amended 2026-12-07: an entry may keep the upstream tag in front of the digest

## Background

CLAUDE.md requires that every built-in (recommended) image used by an inference template is published as `gpuworks/gpuworks-runner:<backend><framework version>[-<model>]-<engine><version>-rN`, and that template images can be pulled directly from the public internet. Both rules constrain images we publish ourselves; neither says whether a template may reference an image someone else publishes. In practice:

- On GitHub master as of 2026-12-07, the built-in catalog has 390 models and 1339 specs; 97 specs (30 models) have an `image` outside the `gpuworks/` namespace.
- When QA took stock in the test environment on 2026-11-23, upstream templates had 69 such specs. About 8 were fixed since, and about 36 were added, mostly by the Qwen4-35B-A3B template added between 12-03 and 12-05 (23 specs across NVIDIA, Ascend, Hygon and PPU). Nothing constrains them, so the count keeps growing.
- Only about 27 of the 97 have an existing official equivalent and can be switched directly. The other ~70 are model day-0 images: builds an upstream engine project or a chip vendor publishes for one new model, with the model's name in the tag, referenced by tag in today's templates, such as `lmsysorg/sglang:dev-dsv41`, `vllm/vllm-openai:kimi-k31`, `quay.io/ascend/vllm-ascend:qwen4-35b-a3b-a3` and the Hygon SourceFind community's `custom:*-qwen3.8`. The official runner line follows engine releases; in the weeks after a model ships, these images are the only builds that run it. For example, Qwen4-35B-A3B (`qwen4_moe`) runs on PPU with the vendor's `sglang 0.5.23+qwen4` build, while the official `hggc13.0-sglang0.5.23-r1` (`0.5.23+v0.1.0.ppu2.2.1`) has neither a `qwen4_moe` model class nor a `qwen4` reasoning parser.
- The public-pull check `TestBuiltinTemplateImagesArePubliclyPullable` only rejects `registry.zstack.ai`, so 4 PPU specs ended up referencing a registry under Alibaba's internal domain (`*.alibaba-inc.com`). There are also rolling tags (`lmsysorg/sglang:dev`, `eugr/spark-vllm-b12x:latest`): the same template pulls a different build today than tomorrow.

Moving every template to the official runner right now is not possible: it means a new runner tier for each, re-verified on hardware we mostly do not have (H200, B300, MI355X, A3, M890, GB10). Leaving it unconstrained does not work either: references pile up, and rolling tags and internal addresses slip in.

## Decision

1. **The official runner is the default.** If a built-in template spec runs on a tier of `gpuworks/gpuworks-runner`, it must use that tier (referenced through any of the Docker Hub, quay.io or SWR prefixes). Other images gpuworks publishes (`gpuworks/strata` and the like, the non-recommended built-in images in CLAUDE.md) keep declaring their copies under ADR 0038.
   "In the gpuworks namespace" looks only at the spec's `image`: with the registry host removed, the first path segment is `gpuworks` (the Docker Hub form without a host counts too). Such a spec is not an exception and is not registered; `image_sources` plays no part.

2. **Only a model's day-0 image may be an exception, and only when all three conditions hold:**
   - The official runner has no equivalent tier. An equivalent tier has the same backend (and, where the tier names one, the same model, such as `910b` or `a3`), the same engine, an engine version no lower than the first release that supports the model, covers every platform of the original image (if the original has amd64 and arm64, the tier needs both; GB10 and GH200 nodes are arm64), and is in the image catalog (not `catalog: false`).
   - The image is published by the upstream engine project, the chip vendor or the model publisher. Personal or community builds (such as `eugr/*`) are not exceptions; to use one, push a byte-identical copy to the gpuworks namespace and make the copy the `image`, keeping the original in `image_sources` if wanted (ADR 0038), as the tensorfold GB10 profile does. Under decision 1 such a spec is not an exception.
   - Its content is pinned: every list entry is written `repository[:tag]@sha256:<digest>`, and the digest is required; the upstream tag may stay in front of it, and the day the digest was resolved goes into `note`; an entry that does not keep the tag also records the original tag in `note`. Specs that reference a tag today (including `dev-dsv41`, `kimi-k31` and `qwen4-35b-a3b-a3` from the background) get the digest the tag resolves to on the day they are registered appended to the reference. The digest is required because no test can tell whether a tag will be pushed again, and upstream often re-pushes tags named after a model; two replicas of one deployment could then run different builds, which is also why the image catalog treats `RollingTag` the way it does. The tag may stay because, for an image the image catalog has no record of, the engine release is read from the tag of the spec's `image` (`deploy.ImageEngineVersion`), and defaults that depend on the release use it, such as vLLM's `--max-model-len auto` (from 0.14) and `--enable-per-request-metrics` (from 0.25); a digest-only reference yields no release, and those defaults would be dropped without hardware verification. Keeping the tag does not loosen the pin: only the digest decides which content is pulled. On udocker nodes, each of the two pinned forms currently fails on one path (GWKS-872): udocker's default native pipeline cannot parse `repository:tag@sha256:` and joins the tag and the digest into one manifest path; with native turned off, the CLI path completes a digest-only reference to `repository:latest` before pulling, so the digest check then fails, and it resolves a tag-plus-digest reference through the same native parser. Until the GWKS-872 fix merges, templates that run on udocker nodes cannot use tag-plus-digest, and the change implementing this amendment lands after GWKS-872.

3. **Public pullability applies to every template image, exception or not.** `image` and `image_sources` name only addresses an ordinary user can pull without an internal network. The check `TestBuiltinTemplateImagesArePubliclyPullable` is extended to the known internal domains (`registry.zstack.ai` plus `*.alibaba-inc.com`, and any others found later). This tightens a check and is reviewed separately as a rule change; merging it while the 4 internal references remain would turn CI red, so it merges together with, or after, the change that replaces those references with public copies.

4. **Exceptions are registered with their migration condition.** A new list file, `internal/server/inferencecatalog/seed/upstream_images.yaml`, has one entry per exception image, with typed fields:
   - `image`: a reference carrying a digest (`repository[:tag]@sha256:<digest>`); it matches a spec only when the spec's `image` is the same string.
   - `publisher`: `engine`, `vendor` or `model`, the three publishers of decision 2.
   - `models`: the ids of the models that use it.
   - `platforms`: the platforms of the entry's image, such as `[linux/amd64, linux/arm64]`, written from the manifest the digest resolves to when the entry is registered. The seed test runs offline, so this field is its only source for them.
   - `migrate_when`: the migration condition, written as a runner tier grammar prefix `<backend><framework version>[-<model>]-<engine><minimum version>`, such as `cuda13.0-sglang0.5.24`, `hggc13.0-sglang0.5.24` or `cann9.2-a3-vllm0.32.0`. It means: once the image catalog has a tier that meets all of the following, it is time to migrate.
     - The same backend and the same engine. The same model: if the condition names a model (such as `910b` or `a3`), the tier must be that model; if it names none, the tier must not name one either.
     - A framework version no lower than the condition's.
     - An engine version no lower than the condition's, compared under PEP 440: `0.30.0rc2` < `0.30.0` < `0.30.0.post1`. So a condition of `vllm0.30.0` is not triggered by a `0.30.0rc2` tier; for a pre-release tier to trigger, the condition names a pre-release version (such as `vllm0.32.0rc1`).
     - The tier covers the entry's `platforms`, compared with the tier's `platforms` in the runner matrix.
     - The tier is in the image catalog (not `catalog: false`).

     An entry whose version cannot be named yet says `unknown` and gives the reason in `note`; `unknown` entries get their own look in review.
   - `note`: why the official tier cannot run it, the hardware it was verified on, and the day the digest was resolved (with the original tag when `image` does not keep it).

   A seed test enforces four things:
   - Every template `image` outside the gpuworks namespace (decision 1) is in the list; an unregistered spec fails the test.
   - Every list entry is still referenced by a template; an entry no template uses fails the test and must be deleted.
   - Once an official tier satisfies a `migrate_when`, the test fails and names the specs to migrate.
   - Every list entry carries a digest, and its `publisher` is one of the three publishers.

   The seed test also logs the number of entries, which the release notes of decision 6 take.

5. **Migration: move once the official tier ships a release.** "Ships a release" means a tier that is in the image catalog. When the runner matrix gains a tier that enters the catalog and triggers a `migrate_when`, the same change or the one right after it moves those specs to the official tier, verifies them on the matching hardware and deletes the list entry. Where there is no hardware, the PR says the change is static only. If a spec truly cannot move (the official tier lacks a patch or an operator), push its `migrate_when` to the next version with the reason in `note`; that edit is reviewed separately like any other rule change.

6. **Keeping the pile from growing: the list is the ratchet; there is no total budget.** A new model's day-0 support is ordinary work. A down-only cap on the total would turn every new model into a "relax the budget" rule change, more review noise than it is worth. The list already ratchets: each addition is a visible line in the diff that must name its publisher and migration condition; every entry carries a condition that expires it automatically; and an entry nothing references is forced out by the test. The entry count is listed in every release note for product review; the number comes from the count the seed test logs, and the implementing change adds this step to the [release guide](../dev/release.md).

## Options Not Taken

- **Switch everything to the official runner now**: about 70 new tiers, mostly on hardware we do not have, replacing working day-0 support with unverified images.
- **Require only public pullability, without registration**: no migration trigger, and rolling tags and community builds slip in; that is how today's 97 came about.
- **Let entries that name only a tag, with no digest, into the list (even a version tag upstream promises not to move)**: no test can tell which tag will be pushed again, so every entry would rest on review alone; rejecting tags by a `dev` or `nightly` prefix would also reject day-0 tags such as `dev-dsv41` and `nightly-20260704`. With a digest required on every entry, the test checks everything.
- **A count budget (in `scripts/arch-constraints.txt`)**: it sees the number, not why or when to migrate, and every new model needs a relaxation.
- **An "exception" field in the spec**: it scatters the review basis across 390 model files and changes the template schema (which has to stay compatible when the catalog is distributed to installed servers). The list sits next to the seed tests, outside the template schema and outside the distributed catalog.

## Consequences

- Handling the existing references (GWKS-474):
  - The ~27 specs with an official equivalent are switched in batches, in the order PPU, Ascend 910B, Hygon/ROCm/third-party callable, CUDA omni, each verified first where hardware exists.
  - The 4 internal references are replaced with public copies, merged together with the check extension.
  - The rest go into the list, each with its `migrate_when`. The list and the seed test land in one change. In that change, every spec that references a tag gets the digest the tag resolves to that day appended, with the date in `note`; the community builds (the 5 `eugr/*` specs) first get an gpuworks copy as their `image`, and any without a copy by then are moved or removed before that change.
- The "built-in image naming" section of CLAUDE.md gains one sentence: the non-gpuworks images a template may reference are limited to the exceptions of this ADR, registered in the list.
- This ADR does not change the image catalog, image selection at deploy time or pull order (ADRs 0019, 0038 and 0048 stand), nor how installed servers read templates.

<!-- translation-source-sha256: c0507e950a7a162d906f68e6e60c5b2028693c0f569e29c0235e530938cb23f8 # ADR 0130: Built-in Templates Use the Official Runner by Default; A Model's Day-0 Image May Be an Exception, but It Must Be Registered and Pinned, and the Spec Moves Once an Official Tier Ships a Release -->

<!-- translation-source-sha256: c4f72162e7f02d39ad2f6ef2f0f9e82473abfe7678a206cdecdf1b9c71d3bcc3 ## Background -->

<!-- translation-source-sha256: 3969cac3ffd611113ae960bd1cf7f9a99b2dbddf2991eac00002f44029b0094e ## Decision -->

<!-- translation-source-sha256: d143e6151a3098037a62632ac78dc75fb52fb2fa352196a78ad03053d7d1dde0 ## Options Not Taken -->

<!-- translation-source-sha256: 897b414cdfd578053d4fbcdc4e8d352bbd99e3db263c8e46cc8e1283898dc4c0 ## Consequences -->
