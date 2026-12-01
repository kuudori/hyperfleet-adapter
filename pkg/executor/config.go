package executor

import (
	"context"
	"errors"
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
// deployment config. Nil options are skipped. Pass a non-nil ctx.
func LoadTaskConfig(ctx context.Context, data []byte, opts ...LoadOption) (*TaskConfig, error) {
	loadOpts := make([]LoadOption, 0, len(opts))
	for _, opt := range opts {
		if opt != nil {
			loadOpts = append(loadOpts, opt)
		}
	}
	cfg, err := configloader.LoadTaskConfig(ctx, data, loadOpts...)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, errors.New("task config loader returned no config")
	}
	return &TaskConfig{cfg: cfg}, nil
}
