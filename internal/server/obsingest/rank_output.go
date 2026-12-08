package obsingest

import (
	"strings"

	"gpuworks.ai/gpuworks/internal/server/logstore"
)

// LastOutput is an instance's last container output lines the server
// ingested, oldest first, at most lines of them (blank lines skipped). Agent
// and node lines filed under the instance are not its output. The
// controller reads it when it fails a multi-node generation during startup
// (ADR 0057, 2026-12-02 revision): one bounded, indexed read per rank.
func (o *Pipeline) LastOutput(instanceUUID string, lines int) []string {
	if instanceUUID == "" || lines <= 0 || o.logs == nil {
		return nil
	}
	res, err := o.logs.Search(logstore.Filter{Instance: instanceUUID, Source: logstore.SourceInstance, Limit: lines * 2})
	if err != nil {
		return nil
	}
	var out []string
	// Search returns the newest first.
	for _, entry := range res.Entries {
		if len(out) == lines {
			break
		}
		if line := strings.TrimSpace(entry.Line); line != "" {
			out = append(out, line)
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
