package executor

import (
	"context"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/internal/configloader"
	"github.com/openshift-hyperfleet/hyperfleet-adapter/internal/k8sclient"
	"github.com/openshift-hyperfleet/hyperfleet-adapter/internal/manifest"
	"github.com/openshift-hyperfleet/hyperfleet-adapter/internal/transportclient"
	"k8s.io/client-go/rest"
)

// TransportClient defines the interface for applying, discovering, and deleting
// Kubernetes resources.
type TransportClient = transportclient.TransportClient

// TransportContext carries per-request routing information for a transport backend.
type TransportContext = transportclient.TransportContext

// Registry maps transport names to their configured Entry.
type Registry = transportclient.Registry

// Entry pairs a TransportClient with an optional TargetFunc that builds the
// TransportContext for a resource's transport calls.
type Entry = transportclient.Entry

// TargetFunc builds a [TransportContext] from a resource's static
// GroupVersionKind and template variables. The executor calls it per resource
// (and during pre-discovery when enabled) and may reuse the result across
// calls for that resource.
type TargetFunc = transportclient.TargetFunc

// ApplyOptions configures resource apply operations.
type ApplyOptions = transportclient.ApplyOptions

// ApplyResult holds the outcome of applying a single resource.
type ApplyResult = transportclient.ApplyResult

// DeleteOptions configures resource delete operations.
type DeleteOptions = transportclient.DeleteOptions

// Discovery defines resource discovery configuration passed to DiscoverResources.
type Discovery = manifest.Discovery

// Operation represents the action performed on a resource.
type Operation = manifest.Operation

const (
	// OperationCreate indicates the resource was or should be created.
	OperationCreate Operation = manifest.OperationCreate
	// OperationUpdate indicates the resource was or should be updated.
	OperationUpdate Operation = manifest.OperationUpdate
	// OperationRecreate indicates the resource was or should be deleted and recreated.
	OperationRecreate Operation = manifest.OperationRecreate
	// OperationSkip indicates no apply or delete ran (for example, matching
	// generations or a false lifecycle.create.when).
	OperationSkip Operation = manifest.OperationSkip
	// OperationDelete indicates the resource was or should be deleted.
	OperationDelete Operation = manifest.OperationDelete
)

// KubernetesTransport is the registry key for the default Kubernetes transport.
// A task config loaded by LoadTaskConfig can name only this transport.
const KubernetesTransport = configloader.TransportClientKubernetes

// NewKubernetesTransport creates a TransportClient for the Kubernetes API
// configured by cfg.
func NewKubernetesTransport(ctx context.Context, cfg *rest.Config) (TransportClient, error) {
	c, err := k8sclient.NewClientFromConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return c, nil
}
