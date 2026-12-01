package executor

import (
	"context"
	"io/fs"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/internal/configloader"
)

// TaskConfig holds a validated task config.
type TaskConfig struct {
	cfg *configloader.Config
}

// LoadOption configures how LoadTaskConfig loads a task config.
type LoadOption = configloader.TaskLoadOption

// WithAdapterName sets the adapter name on the loaded task config.
func WithAdapterName(name string) LoadOption {
	return configloader.WithAdapterName(name)
}

// WithTaskFS sets the file system for resolving manifest.ref and build_ref
// files while loading a task config. Without it, any file reference fails
// LoadTaskConfig.
func WithTaskFS(fsys fs.FS) LoadOption {
	return configloader.WithFS(fsys)
}

// LoadTaskConfig parses and validates a task config from YAML bytes without a
// deployment config. Pass a non-nil ctx.
func LoadTaskConfig(ctx context.Context, data []byte, opts ...LoadOption) (*TaskConfig, error) {
	cfg, err := configloader.LoadTaskConfig(ctx, data, opts...)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, nil
	}
	return &TaskConfig{cfg: cfg}, nil
}
