package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"gpuworks.ai/gpuworks/internal/debuglog"
	"gpuworks.ai/gpuworks/internal/server/api"

	"gpuworks.ai/gpuworks/internal/server/diagnostics"
	"gpuworks.ai/gpuworks/internal/server/hub"
	"gpuworks.ai/gpuworks/internal/server/proxy"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// newDiagnostics is the installation's debug sessions and diagnostics
// collections, kept under <data>/diagnostics: the gateway records the
// sessions' requests, and collections read the stores and the log file. A
// server built without a debug tee (tests, embedding) runs without them: the
// result is then a nil interface, which the API reads as "off".
//
// term is the leadership term's view of st (App.termStore): the sessions'
// records, which the debug_session worker of the leader's terms ends and
// shows, follow the term that wrote them, and a collection, which runs
// within the term that leads when it is asked for, reads its records through
// it, so its reads end with the term (GWKS-1024). The checks of a request
// made before anything starts read st.
func newDiagnostics(cfg Config, st, term *store.Store, h *hub.Hub, obs *observability, px *proxy.Proxy, peers *memberBundles, log *slog.Logger) api.Diagnostics {
	if cfg.DebugLog == nil {
		return nil
	}
	m := diagnostics.NewManager(filepath.Join(cfg.DataDir, "diagnostics"), cfg.DebugLog, h, diagnosticsScope{st}, log)
	m.SetRecords(debugSessionRecords{term})
	px.SetRequestRecorder(m)
	m.SetSources(diagnosticsSources{st: term, hub: h, logs: obs.Logs(), ux: obs.UX(), logFile: cfg.LogFile, dataDir: cfg.DataDir, backupsDir: installBackupsDir(cfg)})
	if members := newClusterDiagnostics(cfg); members != nil {
		// A control-plane cluster member's collection covers every member,
		// and its list and downloads the collections every member keeps.
		m.SetCluster(members)
		peers.local = m
		m.SetBundlePeers(peers)
	}
	return m
}

// debugSessionRecords keeps the debug sessions' records in the replicated
// store (store.DebugSessionRecord).
type debugSessionRecords struct{ st *store.Store }

func (r debugSessionRecords) OpenDebugSession(ctx context.Context, rec diagnostics.SessionRecord) error {
	return r.st.OpenDebugSession(ctx, store.DebugSessionRecord{ID: rec.ID, StartedBy: rec.StartedBy, StartedAt: rec.StartedAt, Until: rec.Until})
}

func (r debugSessionRecords) EndDebugSession(ctx context.Context, id string, reason diagnostics.EndReason, at time.Time) error {
	return r.st.EndDebugSession(ctx, id, string(reason), at)
}

func (r debugSessionRecords) EndOpenDebugSessions(ctx context.Context, keep string, reason diagnostics.EndReason, at time.Time) ([]string, error) {
	return r.st.EndOpenDebugSessions(ctx, keep, string(reason), at)
}

func (r debugSessionRecords) LastDebugSession(ctx context.Context) (diagnostics.SessionRecord, bool, error) {
	rec, ok, err := r.st.LastDebugSession(ctx)
	if !ok || err != nil {
		return diagnostics.SessionRecord{}, ok, err
	}
	return diagnostics.SessionRecord{ID: rec.ID, StartedBy: rec.StartedBy, StartedAt: rec.StartedAt, Until: rec.Until, Ended: diagnostics.EndReason(rec.Ended), EndedAt: rec.EndedAt}, true, nil
}

// installBackupsDir is the upgrade backups directory of the installation
// whose server.yaml this is; empty without one, or before any upgrade made it.
func installBackupsDir(cfg Config) string {
	if cfg.ConfigPath == "" {
		return ""
	}
	dir := selfinstall.NewLayout(selfinstall.DirOfConfig(cfg.ConfigPath), cfg.DataDir, "").BackupsDir
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// diagnosticsScope resolves a debug session's scope against the store.
type diagnosticsScope struct{ st *store.Store }

// DeploymentNodes are the nodes the deployments' instances are on: one read
// per deployment, bounded by what an administrator picks.
func (s diagnosticsScope) DeploymentNodes(ids []uint) ([]string, error) {
	seen := map[uint]bool{}
	var out []string
	for _, id := range ids {
		instances, err := s.st.InstancesForDeployment(id)
		if err != nil {
			return nil, err
		}
		for _, inst := range instances {
			if inst.NodeID == 0 || seen[inst.NodeID] {
				continue
			}
			seen[inst.NodeID] = true
			if node, err := s.st.NodeByID(inst.NodeID); err == nil {
				out = append(out, node.UUID)
			}
		}
	}
	return out, nil
}

func (s diagnosticsScope) UnknownDeployment(ids []uint) (uint, bool) {
	for _, id := range ids {
		if _, err := s.st.GetDeployment(id); err != nil {
			return id, true
		}
	}
	return 0, false
}

func (s diagnosticsScope) UnknownNode(uuids []string) (string, bool) {
	for _, uuid := range uuids {
		if _, err := s.st.NodeByUUID(uuid); err != nil {
			return uuid, true
		}
	}
	return "", false
}

// OfflineDiagnosticsRequest is a collection made without the server running
// (gpuworks support-bundle): the data directory's databases and the log file
// are read directly; no node can be asked, so each named node is recorded as
// offline.
type OfflineDiagnosticsRequest struct {
	DataDir string
	DBPath  string
	// Store is the main database, opened by the caller on the backend the
	// build serves, the way every maintenance command opens it
	// (docs/adr/0107); the collection reads it and leaves it open. Nil
	// only with RecordsUnread.
	Store *store.Store
	// RecordsUnread is why the caller could not open the main database:
	// the collection then holds the files and logs, and db fails with it.
	RecordsUnread error
	LogFile       string
	// WorkDir is where the collection is staged and packed; empty means the
	// data directory's diagnostics/bundles, which a full disk refuses.
	WorkDir string
	Request diagnostics.BundleRequest
}

// CollectDiagnosticsOffline builds the collection and answers its archive.
func CollectDiagnosticsOffline(ctx context.Context, in OfflineDiagnosticsRequest, log *slog.Logger) (diagnostics.Bundle, string, error) {
	var m *diagnostics.Manager
	if in.Store == nil {
		if in.RecordsUnread == nil {
			return diagnostics.Bundle{}, "", errors.New("an offline collection needs the main database or why it could not be opened")
		}
		m = diagnostics.NewManager(filepath.Join(in.DataDir, "diagnostics"), debuglog.New(slog.DiscardHandler), offlineNodes{}, noRecordsScope{}, log)
		m.SetSources(recordlessSources{files: diagnosticsSources{logFile: in.LogFile, dataDir: in.DataDir}, why: in.RecordsUnread})
	} else {
		obs, err := openObservability(in.DataDir)
		if err != nil {
			return diagnostics.Bundle{}, "", err
		}
		defer obs.Close()
		m = diagnostics.NewManager(filepath.Join(in.DataDir, "diagnostics"), debuglog.New(slog.DiscardHandler), offlineNodes{}, diagnosticsScope{in.Store}, log)
		m.SetSources(diagnosticsSources{st: in.Store, logs: obs.Logs(), ux: obs.UX(), logFile: in.LogFile, dataDir: in.DataDir})
	}
	if unclassified := unclassifiedCluster(Config{DataDir: in.DataDir, DBPath: in.DBPath, LogFile: in.LogFile}); unclassified != nil {
		// The command said so on its way here; the archive says so too.
		m.SetCluster(unclassified)
	}
	if in.WorkDir != "" {
		m.SetBundleDir(in.WorkDir)
	}
	return m.CollectNow(ctx, in.Request)
}

// offlineNodes answers for a server that is not running: no node is reached.
type offlineNodes struct{}

func (offlineNodes) Online(string) bool { return false }

func (offlineNodes) CallNode(context.Context, string, string, any) (json.RawMessage, error) {
	return nil, errors.New("the server is not running")
}
