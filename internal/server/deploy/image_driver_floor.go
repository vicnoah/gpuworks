package deploy

import (
	"strings"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// ImageSourceOfficial is the catalog source of the images the platform
// publishes: imported only from the image manifest.
const ImageSourceOfficial = "official"

// DriverFloor is the minimum NVIDIA driver a catalog CUDA image states through
// its framework version (ADR 0019, 2026-12-02 amendment). Hard marks the
// platform's own image: it is started without CUDA forward compatibility, so
// below the floor it cannot start and is refused. A floor a user's catalog row
// states is advisory: the platform does not know that image's library path.
type DriverFloor struct {
	Image            string
	Framework        string
	FrameworkVersion string
	Minimum          int
	Hard             bool
}

// DriverFloorOf is the floor of a catalog image, false when it states none: a
// framework other than CUDA, or a CUDA version without a known floor.
func DriverFloorOf(candidate ImageCandidate) (DriverFloor, bool) {
	minimum := accelerator.FrameworkDriverFloor(candidate.Framework, candidate.FrameworkVersion)
	if minimum == 0 {
		return DriverFloor{}, false
	}
	return DriverFloor{
		Image: strings.TrimSpace(candidate.ImageRef), Framework: candidate.Framework, FrameworkVersion: candidate.FrameworkVersion,
		Minimum: minimum, Hard: strings.EqualFold(strings.TrimSpace(candidate.Source), ImageSourceOfficial),
	}, true
}

// Short reports whether a node with these facts is proven below the floor. Only
// an NVIDIA node is judged: its vendor or framework says NVIDIA/CUDA and
// neither says otherwise. Another vendor's driver (an Ascend HDK, a DTK, a PPU
// KMD) is not a CUDA driver, and a node that reports neither is unknown. An
// unknown or unparseable driver is never short.
func (f DriverFloor) Short(vendor, framework, driver string) bool {
	if !nodeRunsFramework(vendor, framework, f.Framework) {
		return false
	}
	_, known, short := accelerator.CUDADriverShortfall(driver, f.FrameworkVersion)
	return known && short
}

// Params are the facts of a refusal on a node reporting driver.
func (f DriverFloor) Params(driver string) map[string]any {
	return map[string]any{
		"image": f.Image, "framework": f.Framework, "framework_version": f.FrameworkVersion,
		"minimum_driver": f.Minimum, "driver": strings.TrimSpace(driver),
	}
}

// refusal is the blocking resolution of the floor's image on a short node.
func (f DriverFloor) refusal(driver string) ImageResolution {
	return ImageResolution{Image: f.Image, Source: "catalog", Blocking: true, Warnings: []messages.Warning{
		messages.NewWarning(messages.WarningImageDriverTooOld, f.Params(driver)),
	}}
}

// hardShortfall is the refusal of candidate on target, false when the
// candidate is not the platform's own CUDA image or the target is not proven
// below its floor.
func hardShortfall(t ImageTarget, candidate ImageCandidate) (ImageResolution, bool) {
	floor, ok := DriverFloorOf(candidate)
	if !ok || !floor.Hard || !floor.Short(t.Vendor, t.Framework, t.DriverVersion) {
		return ImageResolution{}, false
	}
	return floor.refusal(t.DriverVersion), true
}

// driverCompatibilityWarning is the advisory for a level CheckDriverCompat
// reported: what the node has and what the image asks for, with the level and
// the English reason as a fallback (ADR 0067). An unknown level is its own
// code: there is no node fact to set against the requirement.
func driverCompatibilityWarning(t ImageTarget, candidate ImageCandidate, level accelerator.CompatLevel, reason string) messages.Warning {
	if level == accelerator.CompatUnknown {
		return messages.NewWarning(messages.WarningImageDriverUnverified, map[string]any{
			"framework": candidate.Framework, "framework_version": candidate.FrameworkVersion, "level": string(level), "reason": reason,
		})
	}
	return messages.NewWarning(messages.WarningImageDriverCompatibility, map[string]any{
		"framework": candidate.Framework, "framework_version": candidate.FrameworkVersion,
		"driver":             strings.TrimSpace(t.DriverVersion),
		"driver_requirement": accelerator.DriverRequirement(candidate.Framework, candidate.FrameworkVersion),
		"level":              string(level), "reason": reason,
	})
}
