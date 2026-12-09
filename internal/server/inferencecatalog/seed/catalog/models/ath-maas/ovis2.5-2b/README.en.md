# ovis2.5-2b

## GPUWorks benchmark results

### K100 / BW · BF16 (`bf16-callable-hygon-5b05949a`) · K100_AI × 1 (64.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-08 (UTC+8). Engine `callable` (framework version unlabelled by the image), image `image.sourcefind.cn:5000/dcu/admin/base/pytorch@sha256:52f2f4f7d4cc3e420b379f9212e1983d52fd3fd31e7427edcf8a07bf62acc069`, runtime image ID `sha256:8ba136d0c0ab20f2b13125c3837d5e10b4cd425357b9dca1c6f97e8cc312e7b6`. Deployment parallelism was `TP=1`.

Weights came from `AIDC-AI/Ovis2.5-2B` on Hugging Face. The recorded weight revision was `393c932b2a03`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | End-to-end latency p50 | Request throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 946.00 ms | 1.05 req/s | 951.251 ms | 969.409 ms | 4.768 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.
Streaming responses omitted complete token usage, so the table reports measured request-level metrics.
A separate concurrency-4 attempt recorded at least one HTTP 429 because the callable slots were occupied. The log retained only the first exception, so the submission and failure totals are unknown. That attempt is excluded from the table.

In the measurement, concurrency 1 submitted 5 and kept 5. No requests failed or were excluded at these points. Warm-up ran separately. P50 summarizes the small samples shown in the table.

The output budget was 128 tokens per request, and the server omitted complete `usage`. The first payload arrived with the completed response, so the table reports end-to-end latency. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5.
