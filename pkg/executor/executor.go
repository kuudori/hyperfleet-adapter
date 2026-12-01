package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"

	inner "github.com/openshift-hyperfleet/hyperfleet-adapter/internal/executor"
)

type options struct{}

// Option configures an Executor created by New.
type Option func(*options)

// Executor runs a validated task config against event payloads.
type Executor struct {
	inner *inner.Executor
}

// New creates an Executor for cfg using a shallow copy of transports.
func New(cfg *TaskConfig, transports Registry, opts ...Option) (*Executor, error) {
	if cfg == nil || cfg.cfg == nil {
		return nil, errors.New("task config is required")
	}

	o := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	inner, err := inner.NewExecutor(&inner.ExecutorConfig{
		Config:            cfg.cfg,
		TransportRegistry: maps.Clone(transports),
	})
	if err != nil {
		return nil, err
	}

	return &Executor{inner: inner}, nil
}

// Run executes the configured pipeline against data.
//
// Run returns (nil, err) when it cannot start (nil or unbuilt Executor, or nil
// ctx). It does the same when ctx is done before or when the run ends. Phase
// failures appear in [Result.Errors] with a nil error.
func (e *Executor) Run(ctx context.Context, data any) (*Result, error) {
	if e == nil || e.inner == nil {
		return nil, errors.New("executor is not initialized")
	}
	if ctx == nil {
		return nil, errors.New("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("run interrupted: %w", err)
	}

	r := e.inner.Execute(ctx, data)

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("run interrupted: %w", err)
	}

	var errs map[Phase]error
	if len(r.Errors) > 0 {
		errs = maps.Clone(r.Errors)
	}

	return &Result{
		Status:           r.Status,
		Errors:           errs,
		ResourcesSkipped: r.ResourcesSkipped,
		SkipReason:       r.SkipReason,
	}, nil
}
