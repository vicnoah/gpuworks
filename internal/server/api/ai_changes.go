package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
)

// maxConfirmActions bounds the changes one ask carries back confirmed: the
// most one answer holds for the asker.
const maxConfirmActions = 5

// decodeAskChanges reads an ask's permission mode and confirmed changes
// into req, writing the refusal when they are not usable. A confirmed
// change is checked here only for its shape; it is classified - and
// refused when kept from the assistant - when it is made.
func decodeAskChanges(w http.ResponseWriter, body dto.AIAskRequest, req *aihelper.AskRequest) bool {
	mode, ok := aihelper.ParseMode(body.PermissionMode)
	if !ok {
		writeProductError(w, http.StatusBadRequest, ErrorAIPermissionModeInvalid, "unknown permission mode", map[string]any{"mode": body.PermissionMode})
		return false
	}
	req.Mode = mode
	if len(body.ConfirmActions) == 0 {
		return true
	}
	if mode == aihelper.ModeReadOnly {
		writeProductError(w, http.StatusBadRequest, ErrorAIConfirmActionsInvalid, "confirmed changes need a permission mode that allows changes", map[string]any{"reason": "read_only"})
		return false
	}
	if len(body.ConfirmActions) > maxConfirmActions {
		writeProductError(w, http.StatusBadRequest, ErrorAIConfirmActionsInvalid, "too many confirmed changes", map[string]any{"reason": "too_many", "limit": maxConfirmActions})
		return false
	}
	for _, action := range body.ConfirmActions {
		method := strings.ToUpper(action.Method)
		switch method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			writeProductError(w, http.StatusBadRequest, ErrorAIConfirmActionsInvalid, "a confirmed change's method must be POST, PUT, PATCH or DELETE", map[string]any{"reason": "method"})
			return false
		}
		if !strings.HasPrefix(action.Path, "/api/v1/") {
			writeProductError(w, http.StatusBadRequest, ErrorAIConfirmActionsInvalid, "a confirmed change's path must start with /api/v1/", map[string]any{"reason": "path"})
			return false
		}
		if len(action.Body) > 0 && !json.Valid(action.Body) {
			writeProductError(w, http.StatusBadRequest, ErrorAIConfirmActionsInvalid, "a confirmed change's body must be JSON", map[string]any{"reason": "body"})
			return false
		}
		req.Confirmed = append(req.Confirmed, aihelper.Action{Method: method, Path: action.Path, Body: action.Body, Reason: action.Reason})
	}
	return true
}

func aiActionDTO(action aihelper.Action) dto.AIAction {
	return dto.AIAction{Method: action.Method, Path: action.Path, Body: action.Body, Effect: string(action.Effect), Reason: action.Reason}
}
