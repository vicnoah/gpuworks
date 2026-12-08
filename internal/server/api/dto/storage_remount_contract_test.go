package dto

import (
	"encoding/json"
	"testing"
)

// A storage detail's node row says whether an admin can remount it now and,
// when not, why; a row from the list carries neither key (ADR 0116
// decision 4).
func TestStorageNodeRemountWireContract(t *testing.T) {
	can := roundTrip[StorageNodeStatus](t, `{"node_uuid":"n1","node_name":"gpu-01","state":"ready","writable":true,"checks":[{"id":"mount_options","status":"warn","message":{"code":"STORAGE_MOUNT_OPTIONS_OUTDATED","params":{"mounted":"rw,noatime","wanted":"rw,vers=4.1,noatime"},"message":"outdated"}}],"can_remount":true}`)
	if can.CanRemount == nil || !*can.CanRemount || can.RemountBlocked != nil {
		t.Fatalf("remountable row = %+v", can)
	}
	blocked := roundTrip[StorageNodeStatus](t, `{"node_uuid":"n2","node_name":"gpu-02","state":"ready","writable":true,"checks":[{"id":"mount_options","status":"warn","message":{"code":"STORAGE_MOUNT_OPTIONS_OUTDATED","params":{"mounted":"rw,noatime","wanted":"rw,vers=4.1,noatime"},"message":"outdated"}}],"can_remount":false,"remount_blocked":{"code":"STORAGE_REMOUNT_IN_USE","params":{"instances":2},"message":"in use"}}`)
	if blocked.CanRemount == nil || *blocked.CanRemount || blocked.RemountBlocked == nil || blocked.RemountBlocked.Code != "STORAGE_REMOUNT_IN_USE" {
		t.Fatalf("blocked row = %+v", blocked)
	}
	listed := roundTrip[StorageNodeStatus](t, `{"node_uuid":"n3","node_name":"gpu-03","state":"ready","writable":true,"checks":[{"id":"mount_options","status":"pass"}]}`)
	if listed.CanRemount != nil || listed.RemountBlocked != nil {
		t.Fatalf("list row = %+v", listed)
	}
}

// POST /storages/{id}/remount names nodes and answers one result per node in
// the order asked: remounted with the node's options now, or the code and
// params of the refusal (ADR 0116 decision 5).
func TestStorageRemountWireContract(t *testing.T) {
	req := roundTrip[StorageRemountRequest](t, `{"node_uuids":["n1","n2"]}`)
	if len(req.NodeUUIDs) != 2 || req.NodeUUIDs[1] != "n2" {
		t.Fatalf("request = %+v", req)
	}
	resp := roundTrip[StorageRemountResponse](t, `{"results":[{"node_uuid":"n1","remounted":true,"mount_options":"rw,vers=4.1,noatime"},{"node_uuid":"n2","remounted":false,"error":{"code":"STORAGE_REMOUNT_PROBE_FAILED","params":{"detail":"mount.nfs: Connection timed out","reason":"unreachable"},"message":"probe failed"}}]}`)
	if len(resp.Results) != 2 || !resp.Results[0].Remounted || resp.Results[0].Error != nil ||
		resp.Results[1].Remounted || resp.Results[1].MountOptions != "" || resp.Results[1].Error.Params["reason"] != "unreachable" {
		t.Fatalf("response = %+v", resp)
	}
	encoded, err := json.Marshal(StorageRemountResponse{Results: []StorageRemountResult{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"results":[]}` {
		t.Fatalf("empty response = %s", encoded)
	}
}
