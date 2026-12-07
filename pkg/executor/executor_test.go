package executor_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

type fakeTransport struct {
	objects     map[string]*unstructured.Unstructured
	onApplyHook func(ctx context.Context, obj *unstructured.Unstructured) error
	mu          sync.Mutex
	applyCalls  int
	getCalls    int
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{
		objects: make(map[string]*unstructured.Unstructured),
	}
}

func objectKey(gvk schema.GroupVersionKind, namespace, name string) string {
	return gvk.Group + "/" + gvk.Version + "/" + gvk.Kind + "/" + namespace + "/" + name
}

func (f *fakeTransport) ApplyResource(
	ctx context.Context,
	manifest []byte,
	_ *executor.ApplyOptions,
	_ executor.TransportContext,
) (*executor.ApplyResult, error) {
	var obj unstructured.Unstructured
	if err := yaml.Unmarshal(manifest, &obj); err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.applyCalls++
	hook := f.onApplyHook
	f.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, &obj); err != nil {
			return nil, err
		}
	}

	key := objectKey(obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName())
	f.mu.Lock()
	f.objects[key] = obj.DeepCopy()
	f.mu.Unlock()

	return &executor.ApplyResult{Operation: executor.OperationCreate}, nil
}

func (f *fakeTransport) GetResource(
	_ context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
	_ executor.TransportContext,
) (*unstructured.Unstructured, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls++

	key := objectKey(gvk, namespace, name)
	if obj, ok := f.objects[key]; ok {
		return obj.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: gvk.Group, Resource: gvk.Kind}, name)
}

func (f *fakeTransport) DiscoverResources(
	_ context.Context,
	_ schema.GroupVersionKind,
	_ executor.Discovery,
	_ executor.TransportContext,
) (*unstructured.UnstructuredList, error) {
	return &unstructured.UnstructuredList{}, nil
}

func (f *fakeTransport) DeleteResource(
	_ context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
	_ *executor.DeleteOptions,
	_ executor.TransportContext,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, objectKey(gvk, namespace, name))
	return nil
}

const baseTaskYAML = `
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
        name: "ns-{{ .clusterId }}"
        annotations:
          hyperfleet.io/generation: "1"
    discovery:
      by_name: "ns-{{ .clusterId }}"
`

const precondTaskYAML = `
schema_version: "2.0"
params:
  - name: clusterId
    source: event.id
    type: string
    required: true
preconditions:
  - name: require_non_skip
    expression: "clusterId != 'skip-me'"
resources:
  - name: ns
    manifest:
      apiVersion: v1
      kind: Namespace
      metadata:
        name: "ns-{{ .clusterId }}"
        annotations:
          hyperfleet.io/generation: "1"
    discovery:
      by_name: "ns-{{ .clusterId }}"
`

const apiCallTaskYAML = `
schema_version: "2.0"
params:
  - name: clusterName
    source:
      api_call:
        method: GET
        url: "https://api.example.com/clusters"
resources:
  - name: ns
    manifest:
      apiVersion: v1
      kind: Namespace
      metadata:
        name: "ns-test"
        annotations:
          hyperfleet.io/generation: "1"
    discovery:
      by_name: "ns-test"
`

func TestRunSuccess(t *testing.T) {
	ctx := t.Context()
	cfg, err := executor.LoadTaskConfig(ctx, []byte(baseTaskYAML), executor.WithAdapterName("test-adapter"))
	require.NoError(t, err)

	fake := newFakeTransport()
	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	res, err := exec.Run(ctx, map[string]any{"id": "c-123"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, executor.StatusSuccess, res.Status)
	assert.Nil(t, res.Errors)
	assert.False(t, res.ResourcesSkipped)
	assert.Empty(t, res.SkipReason)
	assert.Equal(t, []executor.ResourceOutcome{{Name: "ns", Operation: executor.OperationCreate}}, res.Resources)
	assert.Nil(t, res.Payloads)
	assert.Equal(t, 1, fake.applyCalls)
}

func TestRunPipelineFailure(t *testing.T) {
	ctx := t.Context()
	cfg, err := executor.LoadTaskConfig(ctx, []byte(baseTaskYAML))
	require.NoError(t, err)

	fake := newFakeTransport()
	applyErr := errors.New("apply boom")
	fake.onApplyHook = func(_ context.Context, _ *unstructured.Unstructured) error {
		return applyErr
	}

	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	res, err := exec.Run(ctx, map[string]any{"id": "c-fail"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, executor.StatusFailed, res.Status)
	require.Contains(t, res.Errors, executor.PhaseResources)
	assert.ErrorContains(t, res.Errors[executor.PhaseResources], "apply boom")
	require.Len(t, res.Resources, 1)
	assert.Equal(t, "ns", res.Resources[0].Name)
	assert.Empty(t, res.Resources[0].Operation)
	assert.ErrorContains(t, res.Resources[0].Error, "apply boom")
}

func TestRunPreconditionNotMet(t *testing.T) {
	ctx := t.Context()
	cfg, err := executor.LoadTaskConfig(ctx, []byte(precondTaskYAML))
	require.NoError(t, err)

	fake := newFakeTransport()
	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	res, err := exec.Run(ctx, map[string]any{"id": "skip-me"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, executor.StatusSuccess, res.Status)
	assert.Nil(t, res.Errors)
	assert.True(t, res.ResourcesSkipped)
	assert.NotEmpty(t, res.SkipReason)
	assert.Nil(t, res.Resources)
	assert.Equal(t, 0, fake.applyCalls)
}

const payloadTaskHeaderYAML = `
schema_version: "2.0"
params:
  - name: clusterId
    source: event.id
    type: string
    required: true
post:
  payloads:
    - name: first
      build:
        id: "{{ .clusterId }}"
        gen:
          expression: "9007199254740993"
    - name: gated
      when:
        expression: "clusterId == 'nope'"
      build:
        id: "{{ .clusterId }}"
`

const brokenPayloadsYAML = `
    - name: broken
      build:
        bad: "{{ index .clusterId 99 }}"
    - name: after
      build:
        id: "{{ .clusterId }}"
`

func TestRunPayloads(t *testing.T) {
	onlyFirst := map[string]any{
		"first": map[string]any{"id": "c1", "gen": json.Number("9007199254740993")},
	}

	tests := []struct {
		wantPayloads  map[string]any
		event         any
		name          string
		taskYAML      string
		wantErrPhase  executor.Phase
		wantErrSubstr string
	}{
		{
			name:         "no post actions and a false when",
			taskYAML:     payloadTaskHeaderYAML,
			event:        map[string]any{"id": "c1"},
			wantPayloads: onlyFirst,
		},
		{
			name:          "build failure keeps only earlier payloads",
			taskYAML:      payloadTaskHeaderYAML + brokenPayloadsYAML,
			event:         map[string]any{"id": "c1"},
			wantPayloads:  onlyFirst,
			wantErrPhase:  executor.PhasePostActions,
			wantErrSubstr: "failed to build payload 'broken'",
		},
		{
			name:          "run ends before the post phase",
			taskYAML:      payloadTaskHeaderYAML,
			event:         map[string]any{},
			wantErrPhase:  executor.PhaseParamExtraction,
			wantErrSubstr: "clusterId",
		},
		{
			name:          "event data does not parse",
			taskYAML:      payloadTaskHeaderYAML,
			event:         []byte("{"),
			wantErrPhase:  executor.PhaseParamExtraction,
			wantErrSubstr: "failed to parse event data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := executor.LoadTaskConfig(t.Context(), []byte(tt.taskYAML))
			require.NoError(t, err)
			exec, err := executor.New(cfg, executor.Registry{
				executor.KubernetesTransport: {Client: newFakeTransport()},
			})
			require.NoError(t, err)

			res, err := exec.Run(t.Context(), tt.event)
			require.NoError(t, err)
			assert.Equal(t, tt.wantPayloads, res.Payloads)
			assert.Nil(t, res.Resources)

			if tt.wantErrPhase == "" {
				assert.Equal(t, executor.StatusSuccess, res.Status)
				assert.Nil(t, res.Errors)
				return
			}
			assert.Equal(t, executor.StatusFailed, res.Status)
			require.Len(t, res.Errors, 1)
			assert.ErrorContains(t, res.Errors[tt.wantErrPhase], tt.wantErrSubstr)
		})
	}
}

func TestLoadTaskConfigRejectsPayloadNameCollisions(t *testing.T) {
	tests := []struct {
		name     string
		payloads string
		wantErr  string
	}{
		{
			name: "payload named like a param",
			payloads: `
    - name: clusterId
      build:
        status: ready
`,
			wantErr: `post.payloads[0].name: "clusterId" is also a param name`,
		},
		{
			name: "two payloads with one name",
			payloads: `
    - name: statusPayload
      build:
        status: ready
    - name: statusPayload
      build:
        status: done
`,
			wantErr: "post.payloads: contains duplicate name values",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			taskYAML := `
schema_version: "2.0"
params:
  - name: clusterId
    source: event.id
post:
  payloads:` + tt.payloads

			_, err := executor.LoadTaskConfig(t.Context(), []byte(taskYAML))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestRunContextCanceledBeforeRun(t *testing.T) {
	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(baseTaskYAML))
	require.NoError(t, err)

	fake := newFakeTransport()
	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	res, err := exec.Run(ctx, map[string]any{"id": "c-cancel"})
	assert.Nil(t, res)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 0, fake.getCalls)
	assert.Equal(t, 0, fake.applyCalls)
}

func TestRunContextCanceledDuringRun(t *testing.T) {
	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(baseTaskYAML))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	fake := newFakeTransport()
	fake.onApplyHook = func(runCtx context.Context, _ *unstructured.Unstructured) error {
		cancel()
		return runCtx.Err()
	}

	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	res, err := exec.Run(ctx, map[string]any{"id": "c-mid"})
	assert.Nil(t, res)
	require.ErrorIs(t, err, context.Canceled)
}

func TestRunContextCanceledWhenExecuteSucceeds(t *testing.T) {
	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(baseTaskYAML))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	fake := newFakeTransport()
	fake.onApplyHook = func(_ context.Context, _ *unstructured.Unstructured) error {
		cancel()
		return nil
	}

	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	res, err := exec.Run(ctx, map[string]any{"id": "c-late-cancel"})
	assert.Nil(t, res)
	require.ErrorIs(t, err, context.Canceled)
}

func TestRunInvalidInstanceAndNilContext(t *testing.T) {
	var nilExec *executor.Executor
	res, err := nilExec.Run(t.Context(), map[string]any{"id": "x"})
	assert.Nil(t, res)
	require.Error(t, err)

	zeroExec := &executor.Executor{}
	res, err = zeroExec.Run(t.Context(), map[string]any{"id": "x"})
	assert.Nil(t, res)
	require.Error(t, err)

	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(baseTaskYAML))
	require.NoError(t, err)
	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: newFakeTransport()},
	})
	require.NoError(t, err)

	var nilCtx context.Context
	res, err = exec.Run(nilCtx, map[string]any{"id": "x"})
	assert.Nil(t, res)
	require.Error(t, err)
}

func TestNewValidationErrors(t *testing.T) {
	_, err := executor.New(nil, executor.Registry{
		executor.KubernetesTransport: {Client: newFakeTransport()},
	})
	require.Error(t, err)

	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(baseTaskYAML))
	require.NoError(t, err)

	_, err = executor.New(cfg, nil)
	require.Error(t, err)

	apiCfg, err := executor.LoadTaskConfig(t.Context(), []byte(apiCallTaskYAML))
	require.NoError(t, err)

	_, err = executor.New(apiCfg, executor.Registry{
		executor.KubernetesTransport: {Client: newFakeTransport()},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "clusterName")
}

func TestNewCopiesTransportRegistry(t *testing.T) {
	ctx := t.Context()
	cfg, err := executor.LoadTaskConfig(ctx, []byte(baseTaskYAML))
	require.NoError(t, err)

	original := newFakeTransport()
	replacement := newFakeTransport()
	reg := executor.Registry{
		executor.KubernetesTransport: {Client: original},
	}

	exec, err := executor.New(cfg, reg)
	require.NoError(t, err)

	reg[executor.KubernetesTransport] = executor.Entry{Client: replacement}
	delete(reg, executor.KubernetesTransport)

	res, err := exec.Run(ctx, map[string]any{"id": "c-copy"})
	require.NoError(t, err)
	assert.Equal(t, executor.StatusSuccess, res.Status)
	assert.Equal(t, 1, original.applyCalls)
	assert.Equal(t, 0, replacement.applyCalls)
}

func TestLoadTaskConfigWithTaskFS(t *testing.T) {
	const fsTaskYAML = `
schema_version: "2.0"
params:
  - name: clusterId
    source: event.id
    type: string
    required: true
resources:
  - name: ns
    manifest:
      ref: manifests/ns.yaml
    discovery:
      by_name: "ns-{{ .clusterId }}"
`
	fsys := fstest.MapFS{
		"manifests/ns.yaml": &fstest.MapFile{
			Data: []byte(`
apiVersion: v1
kind: Namespace
metadata:
  name: "ns-{{ .clusterId }}"
  annotations:
    hyperfleet.io/generation: "1"
`),
		},
	}

	ctx := t.Context()
	cfg, err := executor.LoadTaskConfig(ctx, []byte(fsTaskYAML), executor.WithTaskFS(fsys))
	require.NoError(t, err)

	fake := newFakeTransport()
	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: fake},
	})
	require.NoError(t, err)

	res, err := exec.Run(ctx, map[string]any{"id": "c-fs"})
	require.NoError(t, err)
	assert.Equal(t, executor.StatusSuccess, res.Status)
	assert.Equal(t, 1, fake.applyCalls)
}

func TestLoadTaskConfigSkipsNilOption(t *testing.T) {
	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(baseTaskYAML), nil)
	require.NoError(t, err)
	require.NotNil(t, cfg)
}
