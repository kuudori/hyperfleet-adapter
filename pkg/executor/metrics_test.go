package executor_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/executor"
	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/version"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const deleteTaskYAML = baseTaskYAML + `    lifecycle:
      delete:
        when:
          expression: "true"
`

const deletedTotal = "hyperfleet_adapter_resources_deleted_total"

func newMetricsExecutor(
	t *testing.T,
	adapterName string,
	opts ...executor.Option,
) (*executor.Executor, error) {
	t.Helper()
	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(deleteTaskYAML), executor.WithAdapterName(adapterName))
	require.NoError(t, err)
	return executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: newFakeTransport()},
	}, opts...)
}

func runDelete(t *testing.T, exec *executor.Executor) {
	t.Helper()
	res, err := exec.Run(t.Context(), map[string]any{"id": "c-metrics"})
	require.NoError(t, err)
	require.Equal(t, executor.StatusSuccess, res.Status, "errors: %v", res.Errors)
}

func familyNames(t *testing.T, gatherer prometheus.Gatherer) []string {
	t.Helper()
	families, err := gatherer.Gather()
	require.NoError(t, err)
	names := make([]string, 0, len(families))
	for _, f := range families {
		names = append(names, f.GetName())
	}
	return names
}

func deletedCount(t *testing.T, gatherer prometheus.Gatherer, adapterName string) float64 {
	t.Helper()
	families, err := gatherer.Gather()
	require.NoError(t, err)
	want := map[string]string{
		"component":     adapterName,
		"adapter_name":  adapterName,
		"version":       version.Version,
		"resource_type": "Namespace",
		"status":        "success",
	}
	for _, f := range families {
		if f.GetName() != deletedTotal {
			continue
		}
		for _, m := range f.GetMetric() {
			if assert.ObjectsAreEqual(want, labelMap(m)) {
				return m.GetCounter().GetValue()
			}
		}
	}
	require.Failf(t, "series not found", "%s with labels %v", deletedTotal, want)
	return 0
}

func labelMap(m *dto.Metric) map[string]string {
	labels := make(map[string]string, len(m.GetLabel()))
	for _, l := range m.GetLabel() {
		labels[l.GetName()] = l.GetValue()
	}
	return labels
}

func TestMetricsSeparateRegistries(t *testing.T) {
	firstRegistry := prometheus.NewRegistry()
	secondRegistry := prometheus.NewRegistry()

	first, err := newMetricsExecutor(t, "a", executor.WithMetricsRegisterer(firstRegistry))
	require.NoError(t, err)
	second, err := newMetricsExecutor(t, "a", executor.WithMetricsRegisterer(secondRegistry))
	require.NoError(t, err)

	runDelete(t, first)
	runDelete(t, second)

	assert.Equal(t, float64(1), deletedCount(t, firstRegistry, "a"))
	assert.Equal(t, float64(1), deletedCount(t, secondRegistry, "a"))
}

func TestMetricsSharedRegistry(t *testing.T) {
	registry := prometheus.NewRegistry()

	first, err := newMetricsExecutor(t, "a", executor.WithMetricsRegisterer(registry))
	require.NoError(t, err)
	second, err := newMetricsExecutor(t, "a", executor.WithMetricsRegisterer(registry))
	require.NoError(t, err)
	other, err := newMetricsExecutor(t, "b", executor.WithMetricsRegisterer(registry))
	require.NoError(t, err)

	runDelete(t, first)
	runDelete(t, second)
	runDelete(t, other)

	assert.Equal(t, float64(2), deletedCount(t, registry, "a"))
	assert.Equal(t, float64(1), deletedCount(t, registry, "b"))
}

// Run records only the deletion metrics; the event handler owns the others.
func TestMetricsRunLeavesEventMetricsUntouched(t *testing.T) {
	registry := prometheus.NewRegistry()
	exec, err := newMetricsExecutor(t, "a", executor.WithMetricsRegisterer(registry))
	require.NoError(t, err)

	runDelete(t, exec)

	require.Equal(t, float64(1), deletedCount(t, registry, "a"))
	families, err := registry.Gather()
	require.NoError(t, err)
	byName := make(map[string]*dto.MetricFamily, len(families))
	for _, f := range families {
		byName[f.GetName()] = f
	}
	for _, name := range []string{
		"hyperfleet_adapter_events_processed_total",
		"hyperfleet_adapter_errors_total",
		"hyperfleet_adapter_api_auth_failures_total",
	} {
		assert.Empty(t, byName[name].GetMetric(), "%s has series", name)
	}
	duration := byName["hyperfleet_adapter_event_processing_duration_seconds"]
	require.Len(t, duration.GetMetric(), 1)
	assert.Zero(t, duration.GetMetric()[0].GetHistogram().GetSampleCount())
}

func TestMetricsDefaultOff(t *testing.T) {
	before := familyNames(t, prometheus.DefaultGatherer)

	for _, opts := range [][]executor.Option{nil, {executor.WithMetricsRegisterer(nil)}} {
		exec, err := newMetricsExecutor(t, "a", opts...)
		require.NoError(t, err)
		runDelete(t, exec)
	}

	after := familyNames(t, prometheus.DefaultGatherer)
	assert.Equal(t, before, after)
	for _, name := range after {
		assert.False(t, strings.HasPrefix(name, "hyperfleet_adapter_"), "registered globally: %s", name)
	}
}

func TestMetricsRegistrationConflict(t *testing.T) {
	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(prometheus.NewCounter(prometheus.CounterOpts{
		Name: deletedTotal,
		Help: "Owned by the host",
	})))

	exec, err := newMetricsExecutor(t, "a", executor.WithMetricsRegisterer(registry))
	require.ErrorContains(t, err, "register adapter metrics")
	assert.Nil(t, exec)
	assert.Equal(t, []string{deletedTotal}, familyNames(t, registry))
}

func TestMetricsRequireAdapterName(t *testing.T) {
	// Each name leaves the component or adapter_name label empty.
	for _, name := range []string{"", "  ", "adapter-"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			registry := prometheus.NewRegistry()

			exec, err := newMetricsExecutor(t, name, executor.WithMetricsRegisterer(registry))
			require.ErrorContains(t, err, "empty metrics identity")
			assert.Nil(t, exec)
			assert.Empty(t, familyNames(t, registry))
		})
	}
}

func TestMetricsRejectedConfigRegistersNothing(t *testing.T) {
	cfg, err := executor.LoadTaskConfig(t.Context(), []byte(apiCallTaskYAML), executor.WithAdapterName("a"))
	require.NoError(t, err)
	registry := prometheus.NewRegistry()

	exec, err := executor.New(cfg, executor.Registry{
		executor.KubernetesTransport: {Client: newFakeTransport()},
	}, executor.WithMetricsRegisterer(registry))
	require.ErrorContains(t, err, "clusterName")
	assert.Nil(t, exec)
	assert.Empty(t, familyNames(t, registry))
}
