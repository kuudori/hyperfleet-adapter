package consumer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/executor"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type consumerFakeTransport struct {
	objects map[string]*unstructured.Unstructured
	applied []*unstructured.Unstructured
	mu      sync.Mutex
}

func newConsumerFakeTransport() *consumerFakeTransport {
	return &consumerFakeTransport{
		objects: make(map[string]*unstructured.Unstructured),
	}
}

func (f *consumerFakeTransport) ApplyResource(
	_ context.Context,
	manifest []byte,
	_ *executor.ApplyOptions,
	_ executor.TransportContext,
) (*executor.ApplyResult, error) {
	var obj unstructured.Unstructured
	if err := json.Unmarshal(bytes.TrimSpace(manifest), &obj); err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.objects[obj.GetNamespace()+"/"+obj.GetName()] = obj.DeepCopy()
	f.applied = append(f.applied, &obj)
	f.mu.Unlock()

	return &executor.ApplyResult{Operation: executor.OperationCreate}, nil
}

func (f *consumerFakeTransport) GetResource(
	_ context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
	_ executor.TransportContext,
) (*unstructured.Unstructured, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if obj, ok := f.objects[namespace+"/"+name]; ok {
		return obj.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: gvk.Group, Resource: gvk.Kind}, name)
}

func (f *consumerFakeTransport) DiscoverResources(
	_ context.Context,
	_ schema.GroupVersionKind,
	_ executor.Discovery,
	_ executor.TransportContext,
) (*unstructured.UnstructuredList, error) {
	return &unstructured.UnstructuredList{}, nil
}

func (f *consumerFakeTransport) DeleteResource(
	_ context.Context,
	_ schema.GroupVersionKind,
	_, _ string,
	_ *executor.DeleteOptions,
	_ executor.TransportContext,
) error {
	return nil
}

const consumerTaskYAML = `
schema_version: "2.0"
params:
  - name: clusterId
    source: event.id
    type: string
    required: true
resources:
  - name: ns
    manifest:
      apiVersion: v1
      kind: Namespace
      metadata:
        name: "consumer-{{ .clusterId }}"
        annotations:
          hyperfleet.io/generation: "1"
    discovery:
      by_name: "consumer-{{ .clusterId }}"
`

func TestExternalConsumer(t *testing.T) {
	ctx := t.Context()
	cfg, err := executor.LoadTaskConfig(ctx, []byte(consumerTaskYAML))
	if err != nil {
		t.Fatalf("LoadTaskConfig failed: %v", err)
	}

	fake := newConsumerFakeTransport()
	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	res, err := exec.Run(ctx, map[string]any{"id": "ext-42"})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Status != executor.StatusSuccess {
		t.Fatalf("expected StatusSuccess, got %q (errors: %v)", res.Status, res.Errors)
	}

	if len(fake.applied) != 1 {
		t.Fatalf("expected 1 applied resource, got %d", len(fake.applied))
	}
	if got := fake.applied[0].GetName(); got != "consumer-ext-42" {
		t.Fatalf("expected rendered name %q, got %q", "consumer-ext-42", got)
	}
}
