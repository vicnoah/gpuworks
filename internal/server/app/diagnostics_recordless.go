package app

import (
	"context"
	"io"
	"time"

	"gpuworks.ai/gpuworks/internal/server/diagnostics"
)

// recordlessSources are a collection's files without the database: the
// server log, stall reports and role records beside it, and the disks of
// its directories. Each read of a record answers why, so the collection
// marks db as failed with it instead of leaving it silently out.
type recordlessSources struct {
	files diagnosticsSources
	why   error
}

func (s recordlessSources) OpenNodeFiles(context.Context, string, []string) (io.ReadCloser, error) {
	return nil, s.why
}

func (s recordlessSources) InstanceLogs(context.Context, string, time.Time, time.Time, io.Writer, int64) (bool, error) {
	return false, s.why
}

func (recordlessSources) InstanceNodes([]string) ([]string, error)     { return nil, nil }
func (recordlessSources) DeploymentInstances([]uint) ([]string, error) { return nil, nil }

func (s recordlessSources) Snapshot(context.Context, diagnostics.SnapshotScope) (map[string]any, error) {
	return nil, s.why
}

func (s recordlessSources) ServerLogFiles() []string            { return s.files.ServerLogFiles() }
func (s recordlessSources) ServerDirs() []diagnostics.ServerDir { return s.files.ServerDirs() }
func (s recordlessSources) Version() string                     { return s.files.Version() }

// noRecordsScope answers for a collection that names no deployment or node.
type noRecordsScope struct{}

func (noRecordsScope) DeploymentNodes([]uint) ([]string, error) { return nil, nil }
func (noRecordsScope) UnknownDeployment(ids []uint) (uint, bool) {
	if len(ids) > 0 {
		return ids[0], true
	}
	return 0, false
}

func (noRecordsScope) UnknownNode(uuids []string) (string, bool) {
	if len(uuids) > 0 {
		return uuids[0], true
	}
	return "", false
}
