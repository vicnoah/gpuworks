package accelerator

// nvidiaCardSpecs are the NVIDIA models whose published figures the
// platform knows. None is listed yet: an entry needs the name as a vendor
// tool printed it on real hardware, kept as raw output, and no such output
// is on record for any model.
//
// The vendor documents for the first two candidates are known, so whoever
// adds them with raw `nvidia-smi -L` output in hand need not search again:
//
// H100 80GB HBM3 (the SXM5 board: Table 3 of the whitepaper gives HBM3 to
// SXM5 and HBM2e to PCIe):
//   - Compute, dense as printed: "NVIDIA H100 Tensor Core GPU Architecture"
//     V1.04, Table 1 and Table 3,
//     https://resources.nvidia.com/en-us-hopper-architecture/nvidia-h100-tensor-c
//   - Memory bandwidth and the NVLink and PCIe figures: H100 page, Product
//     Specifications table, H100 SXM column,
//     https://www.nvidia.com/en-us/data-center/h100/
//   - NVLink generation: NVLink page, generations table, Fourth Generation
//     column (marked preliminary), https://www.nvidia.com/en-us/data-center/nvlink/
//   - NVLink direction: Hopper architecture page, section "NVLink, NVSwitch,
//     and NVLink Switch System": "900 gigabytes per second (GB/s)
//     bidirectional per GPU", https://www.nvidia.com/en-us/data-center/technologies/hopper-architecture/
//     (read 2026-12-02). The whitepaper's p. 47 agrees: 18 links of 25 GB/s
//     in each direction, 900 GB/s total. The NVLink page does not state the
//     direction.
//   - PCIe direction: the whitepaper, p. 12 and p. 49: PCIe Gen 5 x16 is
//     128 GB/s total, 64 GB/s in each direction.
//
// H200 (the SXM board: 700 W, which the H200 page gives to SXM; NVL is up
// to 600 W):
//   - Compute, memory bandwidth, NVLink and PCIe figures: H200 page,
//     Specifications table, H200 SXM column, marked preliminary; the Tensor
//     Core rows are with sparsity, https://www.nvidia.com/en-us/data-center/h200/
//   - NVLink generation and direction: the NVLink and Hopper architecture
//     pages above; the Hopper page names H200 a Hopper GPU.
//   - PCIe direction: the H100 whitepaper pages above.
//
// Models with no public NVIDIA document, which cannot be listed even with a
// name on record: L20, H20, H20-3e and H800 (China-market parts).
var nvidiaCardSpecs []CardSpec
