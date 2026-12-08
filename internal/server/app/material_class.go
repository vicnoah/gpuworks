package app

import (
	"path"
	"strings"
)

// MaterialClass identifies a source of durable application bytes. A consumer
// must account for every class, including classes with no current references.
// The registry is untagged so the backup coverage guard runs in every build.
type MaterialClass string

const (
	MaterialMasterSecret    MaterialClass = "master-secret"
	MaterialMemberIdentity  MaterialClass = "member-identity"
	MaterialCatalogPackage  MaterialClass = "catalog-package"
	MaterialRuntimeAsset    MaterialClass = "runtime-asset"
	MaterialOfflineImage    MaterialClass = "offline-image"
	MaterialBenchmarkInput  MaterialClass = "benchmark-input"
	MaterialBenchmarkDetail MaterialClass = "benchmark-detail"
	MaterialModelLogo       MaterialClass = "model-logo"
	MaterialSSHHostKeys     MaterialClass = "ssh-host-keys"
	MaterialAgentOverride   MaterialClass = "agent-override"
)

var requiredMaterialClasses = []MaterialClass{
	MaterialMasterSecret, MaterialMemberIdentity, MaterialCatalogPackage, MaterialRuntimeAsset,
	MaterialOfflineImage, MaterialBenchmarkInput, MaterialBenchmarkDetail,
	MaterialModelLogo, MaterialSSHHostKeys, MaterialAgentOverride,
}

// enrollmentDirectory holds the cluster enrollment bundle under the data
// directory.
const enrollmentDirectory = "cluster-enrollment"

func validMaterialConsumerPath(class MaterialClass, name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\x00") || path.IsAbs(name) || path.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return false
	}
	under := func(root string) bool { return strings.HasPrefix(name, root+"/") && len(name) > len(root)+1 }
	switch class {
	case MaterialMasterSecret:
		return name == "master.key"
	case MaterialMemberIdentity:
		return under(enrollmentDirectory) || under("gpuworks.db.join/materials") || under("gpuworks.db.dqlite/.transport") || name == "gpuworks.db.join/member.key" || name == "gpuworks.db.join/config.json" || name == "gpuworks.db.join/materials.commit"
	case MaterialCatalogPackage:
		return under("catalog-packages")
	case MaterialRuntimeAsset:
		return under("catalog-packages") && strings.Contains(name, "/assets/")
	case MaterialOfflineImage:
		return under("images")
	case MaterialBenchmarkInput, MaterialBenchmarkDetail:
		return under("benchmark-artifacts")
	case MaterialModelLogo:
		return under("model-logos")
	case MaterialSSHHostKeys:
		return name == "ssh-hostkeys.json"
	case MaterialAgentOverride:
		return under("dl")
	default:
		return false
	}
}
