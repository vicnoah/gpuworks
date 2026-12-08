package hub

// Caps returns the capabilities the agent advertised, as a copy so callers
// cannot mutate session state.
func (s *Session) Caps() []string {
	if len(s.caps) == 0 {
		return nil
	}
	out := make([]string, len(s.caps))
	copy(out, s.caps)
	return out
}

// HasCap reports whether the agent advertised a capability.
func (s *Session) HasCap(name string) bool {
	for _, c := range s.caps {
		if c == name {
			return true
		}
	}
	return false
}

// ResourceLimitsUnavailable is why a connected node's agent cannot enforce
// container limits (a proto.ErrorResourceLimits* code); empty when it can,
// when it predates saying so, or when the node is not connected.
func (h *Hub) ResourceLimitsUnavailable(nodeUUID string) string {
	s := h.session(nodeUUID)
	if s == nil {
		return ""
	}
	return s.resourceLimitsUnavailable
}
