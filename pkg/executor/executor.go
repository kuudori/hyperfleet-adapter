package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	inner "github.com/openshift-hyperfleet/hyperfleet-adapter/internal/executor"
)

type options struct{}

// Option configures an Executor created by New.
type Option func(*options)

// Executor runs a validated task config against event payloads.
type Executor struct {
	inner        *inner.Executor
	payloadNames []string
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

	ie, err := inner.NewExecutor(&inner.ExecutorConfig{
		Config:            cfg.cfg,
		TransportRegistry: maps.Clone(transports),
	})
	if err != nil {
		return nil, err
	}

	var payloadNames []string
	if cfg.cfg.Post != nil {
		for _, payload := range cfg.cfg.Post.Payloads {
			payloadNames = append(payloadNames, payload.Name)
		}
	}

	return &Executor{inner: ie, payloadNames: payloadNames}, nil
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
		Resources:        resourceOutcomes(r.ResourceResults),
		Payloads:         e.builtPayloads(r),
	}, nil
}

func resourceOutcomes(results []inner.ResourceResult) []ResourceOutcome {
	if len(results) == 0 {
		return nil
	}

	outcomes := make([]ResourceOutcome, len(results))
	for i, r := range results {
		outcomes[i] = ResourceOutcome{Name: r.Name, Operation: r.Operation, Error: r.Error}
	}
	return outcomes
}

// builtPayloads decodes the payloads that the post phase stored in the params.
// A payload that was not built is absent. A stored payload is always JSON text
// from json.Marshal, because the config loader keeps other values off payload names.
func (e *Executor) builtPayloads(r *inner.ExecutionResult) map[string]any {
	if r.CurrentPhase != inner.PhasePostActions || r.ExecutionContext == nil {
		return nil
	}

	var payloads map[string]any
	for _, name := range e.payloadNames {
		raw, ok := r.ExecutionContext.Params[name].(string)
		if !ok {
			continue
		}

		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var value any
		if err := dec.Decode(&value); err != nil {
			continue
		}

		if payloads == nil {
			payloads = make(map[string]any, len(e.payloadNames))
		}
		payloads[name] = value
	}
	return payloads
}
