package store

import (
	"encoding/json"
	"log/slog"
	"strconv"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/dockerlimits"
)

// moveContainerLimitsOutOfDockerArgs moves the CPU and memory limits a
// deployment, a template spec or a deployment's template snapshot stated in
// docker_args into the typed limit fields (ADR 0121 decision 8 and its
// 2026-12-04 amendment). Docker args refuse these options from now on, and a
// deployment's own are judged again at every launch, so none may be left.
//
// dockerlimits.Split reads them as docker does; what has no field (swap, a
// soft reservation, a lone period) or does not parse is dropped and logged.
//
// A converted value fills the layer's field only when the field states
// nothing yet. Rows are rewritten only when they held such an option, and the
// controller does not compare launch fields with an instance's snapshot, so
// the upgrade replaces no running instance.
func moveContainerLimitsOutOfDockerArgs(db *gorm.DB) error {
	if err := moveDeploymentLimitsOutOfDockerArgs(db); err != nil {
		return err
	}
	return moveSpecLimitsOutOfDockerArgs(db)
}

func moveDeploymentLimitsOutOfDockerArgs(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Deployment{}) {
		return nil
	}
	var rows []struct {
		ID                 uint
		Name               string
		ContainerOverrides string
		TemplateSnapshot   string
		CPULimitMillis     int64
		MemoryLimitBytes   int64
	}
	if err := db.Model(&Deployment{}).
		Select("id, name, container_overrides, template_snapshot, cpu_limit_millis, memory_limit_bytes").
		Where("container_overrides LIKE ? OR template_snapshot LIKE ?", `%"docker_args"%`, `%"docker_args"%`).
		Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		updates := map[string]any{}
		overrides, moved, changed := moveLimitsInDocument(row.ContainerOverrides, "deployment", row.Name)
		if changed {
			updates["container_overrides"] = overrides
			if moved.cpuMillis > 0 && row.CPULimitMillis == 0 {
				updates["cpu_limit_millis"] = moved.cpuMillis
			}
			if moved.memoryBytes > 0 && row.MemoryLimitBytes == 0 {
				updates["memory_limit_bytes"] = moved.memoryBytes
			}
		}
		snapshot, movedTemplate, changed := moveLimitsInDocument(row.TemplateSnapshot, "deployment template snapshot", row.Name)
		if changed {
			snapshot, err := setSnapshotLimits(snapshot, movedTemplate)
			if err != nil {
				return err
			}
			updates["template_snapshot"] = snapshot
		}
		if len(updates) == 0 {
			continue
		}
		if err := db.Model(&Deployment{}).Where("id = ?", row.ID).UpdateColumns(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

func moveSpecLimitsOutOfDockerArgs(db *gorm.DB) error {
	if !db.Migrator().HasTable(&InferenceSpecRow{}) {
		return nil
	}
	var rows []struct {
		ID               uint
		Name             string
		DockerArgs       string
		CPULimitMillis   int64
		MemoryLimitBytes int64
	}
	if err := db.Model(&InferenceSpecRow{}).Select("id, name, docker_args, cpu_limit_millis, memory_limit_bytes").
		Where("docker_args LIKE ?", `%-%`).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		var args []string
		if json.Unmarshal([]byte(row.DockerArgs), &args) != nil {
			continue
		}
		kept, moved := moveLimitArgs(args, "template spec", row.Name)
		if len(kept) == len(args) {
			continue
		}
		encoded, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		updates := map[string]any{"docker_args": string(encoded)}
		if moved.cpuMillis > 0 && row.CPULimitMillis == 0 {
			updates["cpu_limit_millis"] = moved.cpuMillis
		}
		if moved.memoryBytes > 0 && row.MemoryLimitBytes == 0 {
			updates["memory_limit_bytes"] = moved.memoryBytes
		}
		if err := db.Model(&InferenceSpecRow{}).Where("id = ?", row.ID).UpdateColumns(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

// movedLimits are the limits taken out of one layer's docker args; zero is
// none.
type movedLimits struct {
	cpuMillis, memoryBytes int64
}

// moveLimitArgs takes the limit options out of one layer's docker args
// (dockerlimits.Split) and logs what has no field, naming the layer and row.
func moveLimitArgs(args []string, kind, name string) ([]string, movedLimits) {
	kept, limits, dropped := dockerlimits.Split(args)
	for _, d := range dropped {
		slog.Warn("container limit dropped from docker args", "layer", kind, "name", name, "arg", d.Option+"="+d.Value, "reason", d.Reason)
	}
	return kept, movedLimits{cpuMillis: limits.CPUMillis, memoryBytes: limits.MemoryBytes}
}

// moveLimitsInDocument takes the limit options out of the docker_args of a
// JSON object (a deployment's container overrides, a template snapshot). Every
// other key keeps its bytes; changed is false when there was nothing to move.
func moveLimitsInDocument(document, kind, name string) (string, movedLimits, bool) {
	doc := map[string]json.RawMessage{}
	if json.Unmarshal([]byte(document), &doc) != nil || doc == nil {
		return document, movedLimits{}, false
	}
	var args []string
	if raw, ok := doc["docker_args"]; !ok || json.Unmarshal(raw, &args) != nil {
		return document, movedLimits{}, false
	}
	kept, moved := moveLimitArgs(args, kind, name)
	if len(kept) == len(args) {
		return document, movedLimits{}, false
	}
	if len(kept) == 0 {
		delete(doc, "docker_args")
	} else {
		encoded, err := json.Marshal(kept)
		if err != nil {
			return document, movedLimits{}, false
		}
		doc["docker_args"] = encoded
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return document, movedLimits{}, false
	}
	return string(encoded), moved, true
}

// setSnapshotLimits writes the moved limits into a snapshot's
// cpu_limit_millis and memory_limit_bytes keys, unless they already state one.
func setSnapshotLimits(document string, moved movedLimits) (string, error) {
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		return "", err
	}
	for key, value := range map[string]int64{"cpu_limit_millis": moved.cpuMillis, "memory_limit_bytes": moved.memoryBytes} {
		var stated int64
		if raw, ok := doc[key]; ok && json.Unmarshal(raw, &stated) == nil && stated != 0 {
			continue
		}
		if value > 0 {
			doc[key] = json.RawMessage(strconv.FormatInt(value, 10))
		}
	}
	encoded, err := json.Marshal(doc)
	return string(encoded), err
}
