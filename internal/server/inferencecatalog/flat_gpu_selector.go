package inferencecatalog

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// validateSelector and validateUnsupported check a spec's GPU predicate and a
// model's unsupported GPU entries.
func validateSelector(where string, selector *GPUSelector) error {
	if selector.ArchID != "" && strings.TrimSpace(selector.ArchID) == "" {
		return fmt.Errorf("%s has blank gpus.arch_id", where)
	}
	selector.Vendor = strings.ToLower(strings.TrimSpace(selector.Vendor))
	selector.CC = strings.TrimSpace(selector.CC)
	selector.Name = strings.TrimSpace(selector.Name)
	selector.ArchID = strings.TrimSpace(selector.ArchID)
	if selector.Vendor == "" {
		return fmt.Errorf("%s requires gpus.vendor", where)
	}
	if selector.CC != "" && !ccExpression.MatchString(selector.CC) {
		return fmt.Errorf("%s has invalid gpus.cc %q", where, selector.CC)
	}
	if strings.Contains(selector.CC, "..") {
		bounds := strings.Split(selector.CC, "..")
		lo, loErr := strconv.ParseFloat(bounds[0], 64)
		hi, hiErr := strconv.ParseFloat(bounds[1], 64)
		if loErr != nil || hiErr != nil || lo > hi {
			return fmt.Errorf("%s has invalid gpus.cc range %q", where, selector.CC)
		}
	}
	if selector.Name != "" {
		if _, err := regexp.Compile("(?i)" + selector.Name); err != nil {
			return fmt.Errorf("%s has invalid gpus.name: %w", where, err)
		}
	}
	return nil
}

func validateUnsupported(modelID string, index int, item *UnsupportedGPU) error {
	if err := validateSelector(fmt.Sprintf("model %s unsupported %d", modelID, index), &item.GPUs); err != nil {
		return err
	}
	item.Quantization = strings.ToLower(strings.TrimSpace(item.Quantization))
	item.Reason = strings.TrimSpace(item.Reason)
	if item.Reason == "" {
		return fmt.Errorf("model %s unsupported %d requires reason", modelID, index)
	}
	return nil
}
