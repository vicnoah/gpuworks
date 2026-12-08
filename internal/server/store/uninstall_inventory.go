package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/zstack/cloud"
	"gpuworks.ai/gpuworks/internal/uninstallcheck"
)

// ReadUninstallInventory reads only whitelisted persisted facts. Unlike Open it
// never initializes a database, migrates a schema, changes permissions or sets
// journal mode. Missing/older schemas remain unknown instead of appearing empty.
// Persisted status is not evidence that remote processes or billing have stopped.
func ReadUninstallInventory(ctx context.Context, path string) []uninstallcheck.Item {
	ctx, cancel := context.WithTimeout(ctx, uninstallReadTimeout)
	defer cancel()
	unknown := func() []uninstallcheck.Item {
		return []uninstallcheck.Item{{ID: "server.database", Status: uninstallcheck.Unknown, Summary: "Persisted resource inventory could not be captured safely within the read-only snapshot limits", Action: "Check the local database, read permissions and temporary disk space; retry when database writes settle and no rollback journal remains. Snapshots allow 256 MiB per database/WAL file and 10 seconds. Inspect nodes and cloud accounts, or explicitly retain resources with --keep-resources."}}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return unknown()
	}
	snapshot, cleanup, err := uninstallSnapshot(ctx, path)
	if err != nil {
		return unknown()
	}
	defer cleanup()
	dsn := readOnlyDSN("file:" + (&url.URL{Path: snapshot}).EscapedPath())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return unknown()
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return unknown()
	}
	defer func() { _ = tx.Rollback() }()
	return uninstallInventoryFrom(ctx, tx)
}

// uninstallQuerier is the read transaction the inventory queries run in.
type uninstallQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// UninstallDatabaseUnknown is the one checklist item of a database the
// inventory could not read, with the reason code (messages.ErrorUninstall*) a
// script reads instead of the summary.
func UninstallDatabaseUnknown(code, summary, action string, details ...string) []uninstallcheck.Item {
	return []uninstallcheck.Item{{ID: "server.database", Status: uninstallcheck.Unknown, Code: code, Summary: summary, Details: details, Action: action}}
}

// uninstallReadTimeout bounds the inventory queries; starting a replicated
// database's process has its own bound (uninstallStartTimeout).
const (
	uninstallReadTimeout  = 10 * time.Second
	uninstallStartTimeout = time.Minute
)

// ReadUninstallInventoryWith is ReadUninstallInventory on o.Backend. A
// replicated database is opened the way a maintenance command opens it,
// without migration (o.Release included); a build without the cluster
// runtime reports a replicated database it cannot read with
// messages.ErrorUninstallDatabaseNeedsClusterRuntime.
func ReadUninstallInventoryWith(ctx context.Context, path string, o OpenOptions) []uninstallcheck.Item {
	if !o.Backend.Replicated() {
		if o.Release != nil {
			defer o.Release()
		}
		if err := refuseBesideReplica(path); err != nil {
			return UninstallDatabaseUnknown(messages.ErrorUninstallDatabaseNeedsClusterRuntime, "The database is replicated, which this gpuworks build cannot read", "Run uninstall with the installed gpuworks binary, which is built with the cluster runtime, or explicitly retain resources with --keep-resources.", err.Error())
		}
		return ReadUninstallInventory(ctx, path)
	}
	var items []uninstallcheck.Item
	start, cancel := context.WithTimeout(ctx, uninstallStartTimeout)
	defer cancel()
	err := readMaintenanceWith(start, path, o, func(ctx context.Context, db *gorm.DB) error {
		read, cancel := context.WithTimeout(ctx, uninstallReadTimeout)
		defer cancel()
		// One snapshot for every query, on the guarded pool: the queries
		// only read.
		tx := db.WithContext(read).Begin()
		if tx.Error != nil {
			return tx.Error
		}
		defer tx.Rollback()
		items = uninstallInventoryFrom(read, tx.Statement.ConnPool)
		return nil
	})
	if err != nil {
		var inUse *DatabaseInUseError
		if errors.As(err, &inUse) {
			return UninstallDatabaseUnknown(messages.ErrorUninstallDatabaseInUse, "Another gpuworks process holds the replicated database", "Stop the server with `gpuworks stop --dir <installation>` and run uninstall again, or explicitly retain resources with --keep-resources.", err.Error())
		}
		return UninstallDatabaseUnknown(messages.ErrorUninstallDatabaseNotRead, "Persisted resource inventory could not be read from the replicated database", "Check the details, or inspect nodes and cloud accounts and explicitly retain resources with --keep-resources.", err.Error())
	}
	return items
}

// uninstallInventoryFrom runs the whitelisted inventory queries in tx.
func uninstallInventoryFrom(ctx context.Context, tx uninstallQuerier) []uninstallcheck.Item {
	// Queries name the migrated columns, not the Go fields: GORM spells
	// Instance.GPUIndexes' column "gp_uindexes", so it is aliased back to the
	// readable name the checklist details print.
	checks := []struct {
		id, table, query, action string
		classify                 func([]string) string
	}{
		{"server.nodes", "nodes", `SELECT id, uuid, name, state FROM nodes ORDER BY id`, "On every listed node stop or migrate inference workloads, verify GPU processes and ports locally, then uninstall its agent separately. Offline status does not prove workloads stopped.", func([]string) string { return uninstallcheck.Unknown }},
		{"server.deployments", "deployments", `SELECT id, name, desired_state FROM deployments ORDER BY id`, "Stop or delete active deployments in GPUWorks and wait for instance cleanup before removing the control plane.", func(v []string) string {
			switch DeploymentState(v[2]) {
			case DeployStopped:
				return uninstallcheck.Warn
			case DeployActive, DeployDeleting:
				return uninstallcheck.Blocked
			default:
				return uninstallcheck.Unknown
			}
		}},
		{"server.instances", "instances", `SELECT id, uuid, deployment_id, node_id, state, container_id, api_port, gp_uindexes AS gpu_indexes FROM instances ORDER BY id`, "Stop or migrate these instances and verify their containers, GPU allocations and API ports on the corresponding nodes. Database state alone cannot confirm remote cleanup.", func(v []string) string {
			switch v[4] {
			case proto.InstStopped, proto.InstFailed:
				return uninstallcheck.Warn
			case proto.InstPending, proto.InstPulling, proto.InstStarting, proto.InstOptimizing, proto.InstRunning, proto.InstDraining, proto.InstRemoving, proto.InstPendingRemoval:
				return uninstallcheck.Blocked
			default:
				return uninstallcheck.Unknown
			}
		}},
		{"server.provider_instances", "provider_instances", `SELECT id, provider_id, external_id, name, power, node_id FROM provider_instances ORDER BY id`, "Inspect these discovered provider snapshots in the cloud account. Confirm ownership and ongoing charges; stop or release rented resources separately. Uninstall does not call cloud deletion APIs.", func([]string) string { return uninstallcheck.Unknown }},
		{"server.cloud_leases", "cloud_resource_leases", `SELECT id, provider_id, cloud_host_id, node_uuid, instance_uuid, resource_type, resource_id, amount, unit, state FROM cloud_resource_leases WHERE state IS NULL OR state <> 'released' ORDER BY id`, "Release or reconcile these GPUWorks cloud reservations before uninstalling. Preserve their identifiers for manual reconciliation if retaining resources or purging the database.", func(v []string) string {
			switch v[9] {
			case cloud.CloudLeaseReserved, cloud.CloudLeaseReservePending, cloud.CloudLeaseReleasePending:
				return uninstallcheck.Blocked
			default:
				return uninstallcheck.Unknown
			}
		}},
	}
	items := make([]uninstallcheck.Item, 0, len(checks))
	for _, check := range checks {
		item := uninstallcheck.Item{ID: check.id, Status: uninstallcheck.Pass, Summary: "No records in persisted " + check.table, Action: check.action}
		rows, err := tx.QueryContext(ctx, check.query)
		if err != nil {
			item.Status = uninstallcheck.Unknown
			item.Summary = "Persisted " + check.table + " inventory unavailable (schema or read error)"
			items = append(items, item)
			continue
		}
		cols, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			item.Status = uninstallcheck.Unknown
			item.Summary = "Persisted " + check.table + " inventory unavailable"
			items = append(items, item)
			continue
		}
		for rows.Next() {
			values := make([]sql.NullString, len(cols))
			dest := make([]any, len(cols))
			for idx := range values {
				dest[idx] = &values[idx]
			}
			if err := rows.Scan(dest...); err != nil {
				item.Status = uninstallcheck.Unknown
				break
			}
			fields := make([]string, len(cols))
			raw := make([]string, len(cols))
			for idx, v := range values {
				raw[idx] = v.String
				fields[idx] = fmt.Sprintf("%s=%q", cols[idx], v.String)
			}
			item.Details = append(item.Details, strings.Join(fields, " "))
			status := check.classify(raw)
			if status == uninstallcheck.Unknown || item.Status == uninstallcheck.Pass || (status == uninstallcheck.Blocked && item.Status != uninstallcheck.Unknown) {
				item.Status = status
			}
		}
		if rows.Err() != nil {
			item.Status = uninstallcheck.Unknown
		}
		_ = rows.Close()
		if item.Status != uninstallcheck.Pass {
			item.Summary = fmt.Sprintf("%d persisted %s records; live remote status is unverified", len(item.Details), check.table)
		}
		items = append(items, item)
	}
	return items
}
