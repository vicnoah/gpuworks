package engine

import (
	"context"

	"gpuworks.ai/gpuworks/internal/proto"
)

// EnterStorage waits until no storage the paths lie on is being remounted
// and returns the function that ends the wait; an error (a *proto.RPCError
// coded proto.ErrorStorageRemounting) when a remount held one longer than a
// remount may take (ADR 0116 decision 5).
type EnterStorage func(ctx context.Context, paths []string) (release func(), err error)

// WithStorageGate injects the node's storage gate. The engine passes it just
// before it creates a new container: an instance it holds already counts as
// using its storages, so a remount that started first refuses, and one that
// is under way finishes before the container binds the mount point.
func WithStorageGate(enter EnterStorage) EngineOption {
	return func(engine *Engine) {
		engine.enterStorage = enter
	}
}

// passStorageGate waits for any remount of the storages spec binds. False
// when it waited too long; the launch has then failed with the gate's code.
func (e *Engine) passStorageGate(ctx context.Context, spec proto.InstanceDesiredState) bool {
	if e.enterStorage == nil {
		return true
	}
	paths := make([]string, 0, 1+len(spec.Mounts))
	if spec.ModelPath != "" {
		paths = append(paths, spec.ModelPath)
	}
	for _, mount := range spec.Mounts {
		if mount.Source != "" {
			paths = append(paths, mount.Source)
		}
	}
	release, err := e.enterStorage(ctx, paths)
	if err != nil {
		e.failLaunch(spec, err, proto.ErrorStorageRemounting, proto.PhaseContainerPrepare, err.Error())
		return false
	}
	release()
	return true
}
