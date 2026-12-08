package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// ControlPlaneIdentity names this gpuworks installation on shared storages.
type ControlPlaneIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// controlPlaneMu serializes creating the identity: two first uses at once
// would each make one, and the heartbeat directory would split between them.
var controlPlaneMu sync.Mutex

// EnsureControlPlaneIdentity returns the identity, creating it on first use,
// and only after it is persisted. A read that fails is returned and nothing is
// written: on a cluster the read runs with every business generation and every
// desired-state build, often around an election, and an identity created then
// would replace the installation's and split its heartbeat directory on every
// shared storage.
func (s *Store) EnsureControlPlaneIdentity() (ControlPlaneIdentity, error) {
	controlPlaneMu.Lock()
	defer controlPlaneMu.Unlock()
	return s.ensureControlPlaneIdentityLocked()
}

func (s *Store) ensureControlPlaneIdentityLocked() (ControlPlaneIdentity, error) {
	raw, err := s.LookupSetting(SettingControlPlane)
	if err != nil {
		return ControlPlaneIdentity{}, fmt.Errorf("read control plane identity: %w", err)
	}
	if identity, err := decodeControlPlaneIdentity(raw); err == nil {
		return identity, nil
	}
	var identity ControlPlaneIdentity
	identity.ID = auth.NewUUID()
	identity.Name = "gpuworks-" + identity.ID[:8]
	b, err := json.Marshal(identity)
	if err != nil {
		return identity, err
	}
	if err := s.SetSetting(SettingControlPlane, string(b)); err != nil {
		return identity, fmt.Errorf("save control plane identity: %w", err)
	}
	return identity, nil
}

// decodeControlPlaneIdentity reads a control_plane value: an object with an
// id. What it refuses is replaced by a new identity on first use.
func decodeControlPlaneIdentity(raw string) (ControlPlaneIdentity, error) {
	var identity ControlPlaneIdentity
	if err := json.Unmarshal([]byte(raw), &identity); err != nil {
		return ControlPlaneIdentity{}, errors.New("control_plane must be a JSON object with this installation's id and name")
	}
	if identity.ID == "" {
		return ControlPlaneIdentity{}, errors.New("control_plane must have an id")
	}
	return identity, nil
}

// SetControlPlaneName renames this installation as other control planes see it.
func (s *Store) SetControlPlaneName(name string) (ControlPlaneIdentity, error) {
	controlPlaneMu.Lock()
	defer controlPlaneMu.Unlock()
	identity, err := s.ensureControlPlaneIdentityLocked()
	if err != nil {
		return identity, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return identity, errors.New("control plane name must be 1-64 characters")
	}
	identity.Name = name
	b, err := json.Marshal(identity)
	if err != nil {
		return identity, err
	}
	return identity, s.SetSetting(SettingControlPlane, string(b))
}
