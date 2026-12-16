# HyperFleet Adapter Metrics

> **Audience:** SREs building dashboards and operators monitoring the adapter.

All metrics are exposed on the `/metrics` endpoint (port 9090) in Prometheus format. No additional configuration is needed.

The Helm chart includes a **ServiceMonitor** template for automatic discovery by the [Prometheus Operator](https://github.com/prometheus-operator/prometheus-operator). It is disabled by default (`monitoring.serviceMonitor.enabled: false`) and scrapes the `/metrics` endpoint every 30s with `honorLabels: true` to preserve the adapter's `component`, `version`, and `adapter_name` labels. The template is only rendered when the Prometheus Operator CRDs (`monitoring.coreos.com/v1/ServiceMonitor`) are available on the cluster; otherwise it is silently skipped. See the Helm `values.yaml` for configuration options (interval, scrapeTimeout, labels, namespaceSelector).

## Adapter Metrics

The adapter exposes Prometheus metrics following the [HyperFleet Metrics Standard](https://github.com/openshift-hyperfleet/architecture/blob/main/hyperfleet/standards/metrics.md) with the `hyperfleet_adapter_` prefix.

All adapter metrics include `component`, `version`, and `adapter_name`. The `build_info` metric also includes `commit`; these label values are fixed at startup.

### Baseline Metrics

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `hyperfleet_adapter_build_info` | Gauge | `component`, `version`, `commit`, `adapter_name` | Build information (always 1) |
| `hyperfleet_adapter_up` | Gauge | `component`, `version`, `adapter_name` | Whether the adapter is up and running (1=up, 0=shutting down) |

### Event Processing Metrics

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `hyperfleet_adapter_events_processed_total` | Counter | `component`, `version`, `adapter_name`, `status` | Total CloudEvents processed. Status: `success`, `failed`, `skipped` |
| `hyperfleet_adapter_event_processing_duration_seconds` | Histogram | `component`, `version`, `adapter_name` | End-to-end event processing duration |
| `hyperfleet_adapter_errors_total` | Counter | `component`, `version`, `adapter_name`, `error_type` | Total errors by execution phase |
| `hyperfleet_adapter_api_auth_failures_total` | Counter | `component`, `version`, `adapter_name`, `status_code` | Total HyperFleet API authentication and authorization failures. `status_code` is always `401` or `403` |

#### Status Values

| Status | Description |
|--------|-------------|
| `success` | Event processed successfully with resources applied |
| `skipped` | Event processed successfully but resources skipped (preconditions not met) |
| `failed` | Event processing failed due to an error |

#### Error Types

The `error_type` label on `hyperfleet_adapter_errors_total` corresponds to the execution phase where the error occurred:

| Error Type | Description |
|------------|-------------|
| `param_extraction` | Failed to extract parameters from the event |
| `preconditions` | Precondition evaluation error (not the same as precondition not met) |
| `resources` | Failed to apply Kubernetes resources |
| `post_actions` | Failed to execute post-actions (e.g., status reporting) |

### Resource Deletion Metrics

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `hyperfleet_adapter_resources_deleted_total` | Counter | `component`, `version`, `adapter_name`, `resource_type`, `status` | Total resource deletion operations by Kubernetes kind |
| `hyperfleet_adapter_resource_deletion_duration_seconds` | Histogram | `component`, `version`, `adapter_name`, `resource_type` | Duration of resource deletion operations by Kubernetes kind |
| `hyperfleet_adapter_resource_deletions_in_progress` | Gauge | `component`, `version`, `adapter_name`, `resource_type` | Number of resource deletions currently in progress by Kubernetes kind |

**ConstLabels**: `component`, `version`, and `adapter_name` are set at metric registration and remain constant for the adapter instance.

**Label `resource_type`**: Kubernetes resource kind (e.g., `Namespace`, `ServiceAccount`, `Deployment`). Individual resource instances are tracked via logs/traces, not metrics, per HyperFleet observability architecture.

#### Deletion Status Values

| Status | Description |
|--------|-------------|
| `success` | Resource deleted successfully, or already deleted/not found (desired state achieved) |
| `error` | Deletion operation failed |

#### Histogram Buckets

Both duration histograms (`event_processing_duration_seconds` and `resource_deletion_duration_seconds`) use the following buckets (in seconds), as recommended by the [adapter metrics standard](https://github.com/openshift-hyperfleet/architecture/blob/main/hyperfleet/components/adapter/framework/adapter-metrics.md):

```text
0.1, 0.5, 1, 2, 5, 10, 30, 60, 120
```

This shared bucket configuration enables consistent histogram_quantile queries across both metrics.

### Example PromQL Queries

Event processing success rate:

```promql
(
  sum(rate(hyperfleet_adapter_events_processed_total{status="success"}[5m]))
  /
  sum(rate(hyperfleet_adapter_events_processed_total[5m]))
) * 100
```

p95 event processing duration:

```promql
histogram_quantile(0.95,
  sum by (component, version, le) (
    rate(hyperfleet_adapter_event_processing_duration_seconds_bucket[5m])
  )
)
```

Error rate by phase:

```promql
sum by (error_type) (rate(hyperfleet_adapter_errors_total[5m]))
```

HyperFleet API authentication and authorization failures:

```promql
sum by (status_code) (
  rate(hyperfleet_adapter_api_auth_failures_total{status_code=~"401|403"}[5m])
)
```

## Broker Metrics

The adapter automatically registers Prometheus metrics from the [hyperfleet-broker](https://github.com/openshift-hyperfleet/hyperfleet-broker) library.

### Available Metrics

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `hyperfleet_broker_messages_consumed_total` | Counter | `topic`, `broker_type`, `component`, `version` | Total messages consumed from the broker |
| `hyperfleet_broker_errors_total` | Counter | `topic`, `broker_type`, `error_type`, `component`, `version` | Total message processing errors |
| `hyperfleet_broker_message_duration_seconds` | Histogram | `topic`, `broker_type`, `component`, `version` | Message processing duration |

These metrics use the `hyperfleet_broker_` prefix and include the adapter's `component` and `version` labels. `broker_type` is the configured `broker.type`: `googlepubsub`, `rabbitmq` or `postgres`.

## Alerting and Monitoring

For recommended alerting rules, thresholds, and operational PromQL queries, see [alerts.md](alerts.md).

## Dashboard

A pre-built Grafana dashboard is shipped at `charts/dashboards/hyperfleet-adapter.json` (repo root). It covers all `hyperfleet_adapter_*` metrics across 8 panels: events processed rate, adapter status, event processing duration percentiles, error rate by type, resource deletion rate, deletions in progress, deletion duration percentiles, and deletion rate by resource type.

### Importing

1. Navigate to **Grafana > Dashboards > Import**
2. Upload `charts/dashboards/hyperfleet-adapter.json`
3. Select your Prometheus datasource from the dropdown
4. Click **Import**

The dashboard uses a parameterized `datasource` variable (no hardcoded UIDs) and an `adapter_name` multi-select variable sourced from `hyperfleet_adapter_build_info`, which is available from startup. The "Adapter Status" panel reflects all instances and includes the `adapter_name` label for identifying each one.

Automated provisioning via `hyperfleet-infra` is tracked in [HYPERFLEET-1363](https://issues.redhat.com/browse/HYPERFLEET-1363).
