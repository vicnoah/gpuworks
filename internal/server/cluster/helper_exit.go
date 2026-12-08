package cluster

import (
	"errors"
	"fmt"
	"os/exec"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// explainHelperExit gives an exit of the database process the server
// recognises its code and the facts that go with it; any other exit is
// returned as it is. usage reads the size and free room of the filesystem
// holding dir, as statfs does, which still answers on a full disk.
func explainHelperExit(err error, dir string, usage func(string) (total, avail int64, err error)) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != HelperExitLocalWriteFailed {
		return err
	}
	params := map[string]any{"path": dir}
	room := ""
	if dir != "" && usage != nil {
		if total, avail, statErr := usage(dir); statErr == nil {
			params["total_bytes"], params["available_bytes"] = total, avail
			room = fmt.Sprintf("; %d of %d bytes are free there", avail, total)
		}
	}
	return messages.WrapProductError(messages.ErrorClusterDatabaseLocalWriteFailed,
		fmt.Sprintf("the database process stopped because writing its log in %s failed after the other members had committed it (%v)%s; free space on that disk if it is full: the service starts the member again and it catches up with the cluster", dir, err, room),
		params, err)
}

// helperExitRecord is the log record of an exit explainHelperExit
// recognised: its code and params, or nil.
func helperExitRecord(err error) []any {
	var product *messages.ProductError
	if !errors.As(err, &product) {
		return nil
	}
	record := []any{"code", product.Code()}
	for _, key := range []string{"path", "available_bytes", "total_bytes"} {
		if value, ok := product.Params()[key]; ok {
			record = append(record, key, value)
		}
	}
	return record
}

// argumentAfter is the value given to flag in args, "" when it is absent.
func argumentAfter(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}
