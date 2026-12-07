package executor

import (
	inner "github.com/openshift-hyperfleet/hyperfleet-adapter/internal/executor"
)

// Status represents the overall outcome of a Run call.
type Status = inner.ExecutionStatus

const (
	// StatusSuccess indicates the pipeline completed without phase errors.
	StatusSuccess Status = inner.StatusSuccess
	// StatusFailed indicates at least one pipeline phase failed.
	StatusFailed Status = inner.StatusFailed
)

// Phase identifies a stage of the execution pipeline.
type Phase = inner.ExecutionPhase

const (
	// PhaseParamExtraction is the parameter extraction phase.
	PhaseParamExtraction Phase = inner.PhaseParamExtraction
	// PhasePreconditions is the precondition evaluation phase.
	PhasePreconditions Phase = inner.PhasePreconditions
	// PhaseResources is the resource apply and delete phase.
	PhaseResources Phase = inner.PhaseResources
	// PhasePostActions is the post-action execution phase.
	PhasePostActions Phase = inner.PhasePostActions
)

// Result holds the outcome of running a task config against an event payload.
type Result struct {
	// Errors maps each failed pipeline phase to its error. It is nil when no phase fails.
	Errors map[Phase]error
	// Payloads holds each built post payload by name, decoded from JSON with
	// numbers as [encoding/json.Number]. A payload is absent when its when
	// condition is false, or when it or an earlier payload fails to build.
	// It is nil when no payload is built.
	Payloads map[string]any
	// Status is StatusFailed when Errors is non-empty and StatusSuccess otherwise.
	Status Status
	// SkipReason explains why the pipeline skipped resources when ResourcesSkipped is true.
	SkipReason string
	// Resources holds an outcome for each processed resource, in config order.
	// A failed delete does not stop the resources phase. Any other failure stops
	// it, and that resource is the last entry. It is nil when no resource is processed.
	Resources []ResourceOutcome
	// ResourcesSkipped is true when a precondition fails or does not match.
	// It is false on parameter-extraction failures even though the resources
	// phase does not run.
	ResourcesSkipped bool
}

// ResourceOutcome describes the operation and error for a single configured resource.
type ResourceOutcome struct {
	Error error
	Name  string
	// OperationDelete means the resource took the delete path, not that the
	// object is gone. Operation is empty when the resource fails before an
	// operation is chosen, or when a pending deletion defers the apply.
	Operation Operation
}
