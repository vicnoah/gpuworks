package controller

// register puts run under key, as a peer sync's admission does.
func (r *modelSyncRuns) register(key string, run *modelSyncRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.put(key, run)
}
