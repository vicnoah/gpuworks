package modelscan

import (
	"context"
	"fmt"
	"os"

	"gpuworks.ai/gpuworks/pkg/model/modelmetadata"
)

// InspectDir states what dir holds: the metadata rules' report, every
// finding, the directory's size and the huggingface revision its files share. root, when not empty, is the storage mount dir lies under; metadata
// of dir's ancestors within it is part of the report.
//
// It judges nothing. An error means dir could not be inspected at all
// (absent, not a directory, unreadable, outside root), never that it is not a
// model: what the server may register is decided from the findings.
func InspectDir(ctx context.Context, root, dir string) (modelmetadata.DirInspection, error) {
	// Stat first, so an absent directory is reported as fs.ErrNotExist.
	info, err := os.Stat(dir)
	if err != nil {
		return modelmetadata.DirInspection{}, err
	}
	if !info.IsDir() {
		return modelmetadata.DirInspection{}, fmt.Errorf("path is not a directory: %s", dir)
	}
	var report modelmetadata.Report
	if root != "" {
		report, err = ParseMetadataWithin(ctx, root, dir)
	} else {
		report, err = ParseMetadata(ctx, dir)
	}
	if err != nil {
		return modelmetadata.DirInspection{}, err
	}
	contents, err := readModelDir(dir)
	if err != nil {
		return modelmetadata.DirInspection{}, err
	}
	out := modelmetadata.DirInspection{Path: dir, Report: report, Revision: HuggingFaceCommit(dir)}
	switch {
	case contents.unfinished != "":
		out.Findings = append(out.Findings, modelmetadata.Finding{Check: modelmetadata.CheckUnfinishedDownload, Path: contents.unfinished})
	case contents.payload == 0:
		out.Findings = append(out.Findings, modelmetadata.Finding{Check: modelmetadata.CheckEmptyModelDir})
	default:
		out.SizeBytes = contents.total
	}
	out.Findings = append(out.Findings, report.Findings()...)
	return out, ctx.Err()
}
