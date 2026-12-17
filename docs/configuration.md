# Adapter Configuration Reference

> **Audience:** Operators deploying and configuring the hyperfleet-adapter service.

This document describes the deployment-level `AdapterConfig` options and how to set them
in three formats: YAML, command-line flags, and environment variables.

Overrides are applied in this order: CLI flags > environment variables > YAML file > defaults.

## Config file location

You can point the adapter at a deployment config file with either:

- CLI: `--config` (or `-c`)
- Env: `HYPERFLEET_ADAPTER_CONFIG`

Task config is separate (`--task-config` / `HYPERFLEET_TASK_CONFIG`) and is pure YAML.
Its `schema_version` and resource transport rules are described below. To write one, see the
[Adapter Authoring Guide](adapter-authoring-guide.md).

## YAML options (AdapterConfig)

All fields use **snake_case** naming.

```yaml
adapter:
  name: example-adapter
  # version: "X.Y.Z"   # optional; when set, MAJOR.MINOR must match the running binary

debug_config: false

log:
  level: "info"
  format: "json"
  output: "stdout"

clients:
  hyperfleet_api:
    base_url: "http://hyperfleet-api:8000"
    version: "v1"
    timeout: "10s"
    # ca_file: "/etc/hyperfleet/api-ca/ca.crt"   # optional PEM CA bundle, see below
    retry_attempts: 3
    retry_backoff: "exponential"
    base_delay: "1s"
    max_delay: "30s"
    default_headers:
      X-Example: "value"
    auth:
      token_path: "/var/run/secrets/hyperfleet/token"
      scheme: "Bearer"
      token_cache_ttl: "30s"
  broker:
    subscription_id: "example-subscription"
    topic: "example-topic"
  kubernetes:
    api_version: "v1"
    kube_config_path: "/path/to/kubeconfig"
    qps: 100
    burst: 200

stores:
  remote-store:
    type: redis
    url: "rediss://redis.example.com:6379/0"
transports:
  remote-primary:
    type: remote
    store: remote-store
    target_cluster: "{{ .resourceId }}"
    resource_plurals:
      "v1/ConfigMap": configmaps
      "apps.example.io/v1/Widget": widgets
```

### Top-level fields

- `adapter.name` (string, required): Adapter name. The `adapter_name` metrics label is derived by trimming whitespace and removing a recognized `hyperfleet-adapter-` or `adapter-` prefix, or `-adapter` suffix. Startup fails if the derived value is empty; the error includes the configured adapter name.
- `adapter.version` (string, optional): when set, the binary validates it matches the running version. Only major and minor versions are compared — patch differences are allowed (e.g., config `1.2.0` with binary `1.2.3` is valid). Non-semver versions (e.g., `dev`, `latest`, custom tags) skip validation gracefully.
- `debug_config` (bool, optional): Log the merged config after load. Default: `false`.

### Logging (`log`)

- `log.level` (string, optional): Log level (`debug`, `info`, `warn`, `error`). Default: `info`.
- `log.format` (string, optional): Log format (`text`, `json`). Default: `json`.
- `log.output` (string, optional): Log output destination (`stdout`, `stderr`). Default: `stdout`.

### Transports and stores

`transports` and `stores` are named deployment maps. Names resolve without regard to case.
A resource in a v2 task names a transport with `transport: remote-primary`; an omitted
transport uses local Kubernetes. A local-only deployment can omit both maps.

| Entry | Fields | Requirements |
| --- | --- | --- |
| `transports.<name>` with `type: kubernetes` | `type` | Uses the local Kubernetes client; remote routing fields are invalid. |
| `transports.<name>` with `type: remote` | `type`, `store`, `target_cluster`, `resource_plurals` | All routing fields are required. `store` names a declared store. `target_cluster` is a literal Kubernetes cluster name or a template using defined task parameters. `resource_plurals` maps static `apiVersion/Kind` keys to plural resource names; API groups may contain dots. |
| `stores.<name>` with `type: memory` | `type` | In-process storage that does not survive a restart. No URL is accepted. |
| `stores.<name>` with `type: redis` | `type`, `url` | A valid Redis URL is required. Use `rediss://` when the URL contains credentials. |
| `stores.<name>` with `type: api` | `type`, `url`, and optional `token_path`, `token_scheme`, `ca_file` | The Desire Store REST v1 API, reached through its gateway. `url` is an absolute HTTPS URL (HTTP is allowed for loopback IP addresses and `localhost`) with a host and no user info, query or fragment. A trailing `/` is ignored, and any path is kept as a prefix of every request path. `token_path` is the absolute path of the projected service-account token; it defaults to `/var/run/secrets/hyperfleet-desire-store/token`. `token_scheme` is the `Authorization` scheme; it defaults to `Bearer`, the scheme that the store API specification declares. The HyperFleet gateway in hyperfleet-infra sends a token to Kubernetes TokenReview only when the header starts with `ServiceAccount `, so set `token_scheme: ServiceAccount` behind a gateway with that rule. `ca_file` is the absolute path of a PEM bundle that the store client trusts in addition to the system roots. |

Every declared store must be used by a remote transport. Store connection settings
belong in deployment config; task config has no environment or flag overrides.

#### API store

An `api` store sends the projected service-account token in `token_path` with every
request, and re-reads the file each time. Enable `adapterConfig.desireStore.auth` in the
chart to mount a token with the `hyperfleet-desire-store` audience at the default
`token_path`. The adapter fails to start when it cannot read the token or the token has no
`sub` claim. The adapter sends no request at startup, so an unreachable gateway or a
rejected token shows on the first event.

The store API records the token's `sub` (`system:serviceaccount:<namespace>:<name>`) as
the owner of every desire that the adapter writes, so each adapter release needs its own
service account. The chart refuses to render `adapterConfig.desireStore.auth` with the
`default` service account.

The adapter reads `ca_file` once, at startup. After the CA bundle changes, restart the
adapter, for example with `kubectl rollout restart deployment/<name>`. Mount the bundle
with the chart's `extraVolumes` and `extraVolumeMounts`.

<!-- api-store-example -->
```yaml
adapter:
  name: cluster-adapter
stores:
  desire-store:
    type: api
    url: https://desire-store-gateway.example.com
transports:
  remote-primary:
    type: remote
    store: desire-store
    target_cluster: "{{ .resourceId }}"
    resource_plurals:
      "v1/ConfigMap": configmaps
```

#### Remote transport prerequisites

A remote transport does not apply resources to the target cluster itself. The adapter
writes the requested manifests to the store and reads back the state that a remote
applier mirrors from the target cluster. The store and the remote applier
([hyperfleet-applier](https://github.com/openshift-hyperfleet/hyperfleet-applier)) are
deployed and operated separately from the adapter, so provision them before you
declare a `type: remote` transport.

- `target_cluster` is rendered for every event. A template such as `{{ .resourceId }}`
  selects a different target for each HyperFleet cluster, so the remote side needs one
  target for each value the template can render. The rendered value must be a Kubernetes
  DNS-1123 label, and a template may use only built-in variables, task params and
  precondition captures.
- `resource_plurals` must list every `apiVersion/Kind` that tasks deliver through the
  transport. A task manifest of an unlisted kind is rejected when the config loads.
- Keep the store URL out of the ConfigMap when it carries credentials: set it from the
  environment with `HYPERFLEET_STORES_<NAME>_URL` (see
  [Environment variables](#environment-variables)).

### Task schema version

Every task declares the YAML string `schema_version: "2.0"`. For example:

```yaml
schema_version: "2.0"
params:
  - name: resourceId
    source: event.id
resources:
  - name: configMap
    transport: remote-primary
    manifest: {apiVersion: v1, kind: ConfigMap, metadata: {name: example}}
    discovery: {by_name: example}
```

The loader rejects a task without `schema_version`:

```text
schema_version is required; use "2.0". v1 task configs are not supported; see https://github.com/openshift-hyperfleet/hyperfleet-adapter/blob/main/docs/configuration.md#v2-concepts-changed
```

Other version strings and non-string YAML values are also rejected.

### HyperFleet API client (`clients.hyperfleet_api`)

- `base_url` (string): Base URL for HyperFleet API requests.
- `version` (string): API version. Default: `v1`.
- `timeout` (duration string): HTTP client timeout. Default: `10s`.
- `ca_file` (string): Absolute path of a PEM CA bundle that the client trusts in addition to the system roots when verifying the API's TLS certificate. Default: empty, which uses the system roots only. The adapter reads the file once, at startup, and fails to start if it is missing or has no PEM certificate. After the bundle changes, restart the adapter. Mount it with the chart's `extraVolumes` and `extraVolumeMounts` and set `adapterConfig.hyperfleetApi.caFile` (see [Deployment](deployment.md)).
- `retry_attempts` (int): Retry attempts. Default: `3`.
- `retry_backoff` (string): Backoff strategy (`exponential`, `linear`, `constant`). Default: `exponential`.
- `base_delay` (duration string): Initial retry delay. Default: `1s`.
- `max_delay` (duration string): Maximum retry delay. Default: `30s`.
- `default_headers` (map[string]string): Headers added to all API requests.
- `auth.token_path` (string): Absolute path to a file containing a service account token. When set, the token is read from this file and attached as `Authorization: <scheme> <token>` on every request. Typically a Kubernetes projected service account token. Must be an absolute path.
- `auth.scheme` (string): Authorization header scheme used when sending the token. Defaults to `Bearer`. Set to `ServiceAccount` when fronted by a gateway that differentiates human-jwt callers from machine callers.
- `auth.token_cache_ttl` (duration string): How long the token is cached in memory before re-reading the file. Zero (default) means re-read on every request.

### Broker (`clients.broker`)

These fields appear in the **adapter deployment config** and control which events the adapter consumes. The broker connection details (URL, credentials, exchange, database) live in a separate `broker.yaml` file and, for PostgreSQL, in `BROKER_POSTGRES_*` environment variables. The Helm chart manages both.

- `subscription_id` (string, required): A unique identifier for this adapter instance's subscription. **Must be unique across adapter instances** that should each receive all events independently (fan-out). Two adapters with the same `subscription_id` and same queue name will share a queue and compete for messages — each event goes to only one of them. With PostgreSQL, replicas with the same `subscription_id` and `topic` share one cursor and compete in the same way.
- `topic` (string, required): For RabbitMQ, this is the AMQP queue name prefix (not a routing key — see below). Set it to a meaningful value that identifies this adapter's event stream (e.g. `hyperfleet-clusters`). For Google Pub/Sub this is the Pub/Sub topic name. For PostgreSQL this is the event log topic. It must equal the sentinel's `clients.broker.topic`.

Set these values directly in the adapter config YAML. The env var overrides (`HYPERFLEET_BROKER_SUBSCRIPTION_ID`, `HYPERFLEET_BROKER_TOPIC`) exist as an escape hatch but are not required — values in the YAML take effect without them.

### Broker connection config (`broker.yaml`)

The broker connection is configured separately, via a mounted `broker.yaml` (or the Helm `broker.*` values). The hyperfleet-broker library reads this file directly. The adapter's Viper overrides and CLI flags do not apply to it. For PostgreSQL, the library also reads `BROKER_POSTGRES_<FIELD>` environment variables (for example `BROKER_POSTGRES_HOST`), which override the file.

#### Google Pub/Sub

```yaml
broker:
  type: googlepubsub
  googlepubsub:
    project_id: "my-gcp-project"
    topic: "cluster-events"
    subscription_id: "my-adapter-sub"
    dead_letter_topic: ""            # optional
    create_topic_if_missing: false
    create_subscription_if_missing: false
```

#### RabbitMQ

```yaml
broker:
  type: rabbitmq
  rabbitmq:
    url: "amqp://user:pass@rabbitmq:5672/"   # required; amqp:// or amqps://
    exchange: "hyperfleet-clusters"           # required; must match sentinel's clients.broker.topic
    exchange_type: "topic"                    # optional; default: topic
    queue: "my-adapter"                       # optional; see queue naming below
    prefetch_count: 0                         # optional; 0 = broker default
    prefetch_size: 0                          # optional; 0 = no limit
    consumer_tag: ""                          # optional; auto-assigned if empty
    publisher_confirm: false                  # optional; enable publisher confirms
```

**Connecting to the sentinel.** The sentinel publishes events to a RabbitMQ exchange whose name equals the sentinel's `clients.broker.topic` (e.g. `hyperfleet-clusters`). The adapter's `broker.yaml` `exchange` field must match this value exactly — this is the only coupling point between sentinel and adapter.

**Queue naming in RabbitMQ.** The adapter binds a queue to the exchange and consumes from it. The queue name is derived as:

- If `queue` is set: `{queue}-{subscription_id}` (e.g. `my-adapter-adapter-1`)
- If `queue` is omitted: `{topic}-{subscription_id}` (e.g. `hyperfleet-clusters-adapter-1`)

The queue-to-exchange binding always uses an **empty routing key** — all queues bound to the same exchange receive all messages published to it.

**Fan-out vs competing consumers.** Because queue name is derived from both `topic` and `subscription_id`, two adapters sharing the same values for both fields will land on the same queue and compete (each event goes to one adapter). Give each adapter instance a unique `subscription_id` in its adapter config YAML to ensure each gets an independent copy of every event.

`url` and `exchange` are required. `queue` is optional.

#### PostgreSQL

The `postgres` type consumes events from the `event_store` database. The chart renders only the TLS settings into `broker.yaml`:

```yaml
broker:
  type: postgres
  postgres:
    sslmode: "verify-full"                       # verify-full (default) or disable
    ca_cert_file: /etc/hyperfleet/db-ca/ca.crt   # rendered only for verify-full
```

The chart sets the connection fields as environment variables from the Secret named in `broker.postgres.secretName`. The library assembles the connection string from these fields. No connection string appears in values or in the Secret.

| Field | Environment variable | Secret key | Default |
|-------|----------------------|------------|---------|
| `host` | `BROKER_POSTGRES_HOST` | `db.host` | none, required |
| `port` | `BROKER_POSTGRES_PORT` | `db.port` | `5432` |
| `database` | `BROKER_POSTGRES_DATABASE` | `db.name` | none, required |
| `user` | `BROKER_POSTGRES_USER` | `db.user` | none, required |
| `password` | `BROKER_POSTGRES_PASSWORD` | `db.password` | empty |
| `ca_cert_file` | not set by the chart | `ca.crt` | none, required for `verify-full` |

The Secret must contain every `db.*` key, including `db.port` and `db.password`. The library defaults do not replace a missing key: Kubernetes does not start the container until the key exists.

Use the `event_store_app` role for `db.user`. The chart mounts the Secret's `ca.crt` key at `/etc/hyperfleet/db-ca/ca.crt` when `sslmode` is `verify-full`.

The behavior settings have no chart values. To change one, set `BROKER_POSTGRES_<FIELD>` in the chart's `env` list. The library defaults are:

| Field | Default | Purpose |
|-------|---------|---------|
| `pool_max_conns` | `10` | Connection pool size |
| `poll_interval` | `1s` | Idle poll cadence |
| `fetch_cooldown` | `100ms` | Pause after a range, so replicas of one subscription interleave |
| `batch_size` | `10` | Events reserved per range claim |
| `grace_period` | `5s` | Wait before a sequence hole is skipped as a rolled-back insert. Must exceed the longest publish transaction, or the skip can drop an in-flight event |
| `lease_duration` | `30s` | Lifetime of a range claim, used for crash recovery |
| `max_attempts` | `5` | Delivery attempts per event before the subscription skips it |
| `retry_backoff` | `200ms` | Delay before a released range is reclaimed |
| `retention` | `24h` | Window the subscriber passes to the maintenance routine, which drops expired partitions |

Keep `retention` the same for every subscriber of one database. The shortest window of any caller decides which partitions the routine drops. See the [hyperfleet-broker README](https://github.com/openshift-hyperfleet/hyperfleet-broker#postgresql-configuration-event-log-backend) for each field.

**Connecting to the sentinel.** The sentinel appends each event to the event log under its `clients.broker.topic`. The adapter's `clients.broker.topic` must match it exactly. This topic replaces the RabbitMQ exchange as the only coupling point between sentinel and adapter. Each `subscription_id` has its own cursor, so adapters with different IDs each receive every event. A new subscription starts at the current end of the topic.

**Replicas.** Replicas that share one `subscription_id` reserve disjoint sequence ranges (ADR-0031), so each event goes to one replica. Scaling `replicaCount` or the autoscaler is safe. The broker can redeliver events within the retention window (ADR-0031). The adapter acknowledges ordinary task failures. If the broker cannot decode or validate an event, or the handler panics, replicas share one attempt count per topic, subscription and event sequence. After `max_attempts` failures (default 5), the broker skips the event for that subscription and reports a nonfatal error. The adapter logs it and continues consuming. A publish transaction that outlasts `grace_period` can lose its event, so `grace_period` must exceed the longest publish transaction.

**Schema and partitions.** The adapter connects as `event_store_app` and runs no migration. The `event_store` schema comes from the hyperfleet-broker migrations. Sentinel's migration init container applies them and creates today's and tomorrow's partitions (HYPERFLEET-1879). Until the schema exists, the adapter exits at startup and Kubernetes restarts it. Subscribers create and rotate the daily partitions through the `broker_maintenance` routine. The migrations create no partition and no default partition.

**TLS.** `verify-full` with `ca_cert_file` is the transport floor of ADR-0033. The library rejects `require` and `verify-ca` at startup, and the chart schema rejects them too. The library accepts `disable` only with `BROKER_POSTGRES_DEV_OPT_DOWN=true` (local development) or `BROKER_POSTGRES_PROXY_EXCEPTION=true` (TLS ends at a proxy in the same pod). For the proxy exception, set `db.host` to a loopback IP address or a Unix socket path. The broker rejects other hosts, including the name `localhost`. The proxy must verify the upstream PostgreSQL certificate chain and hostname against a trusted CA. The broker cannot check the proxy's upstream connection. Document where TLS terminates and how the unencrypted hop stays inside the pod. Set the appropriate exception through the chart's `env` list only in the corresponding environment.

**CA rotation.** Add the new CA to the connection Secret alongside the old CA and restart the adapter pods before changing the server certificate. After the switch, remove the old CA and restart the pods again.

### Kubernetes (`clients.kubernetes`)

- `api_version` (string): Kubernetes API version.
- `kube_config_path` (string): Path to kubeconfig (empty uses in-cluster auth).
- `qps` (float): Client-side QPS limit (0 uses defaults).
- `burst` (int): Client-side burst limit (0 uses defaults).

### Tracing (OpenTelemetry)

Tracing is configured entirely through environment variables — there is no YAML section.

- `HYPERFLEET_TRACING_ENABLED` (bool): Enable or disable tracing. Default: `true` in the binary, `false` in the Helm chart. Set to `false` to suppress OTLP export errors when no collector is available.

When tracing is enabled, the adapter uses standard [OpenTelemetry environment variables](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/):

| Variable | Description | Default |
|----------|-------------|---------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | OTLP collector endpoint (e.g., `http://otel-collector:4317`) | — (stdout exporter) |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | Signal-specific endpoint; overrides the above for traces only | — |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | Protocol: `grpc` or `http/protobuf` | `grpc` |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL` | Signal-specific protocol override | — |
| `OTEL_SERVICE_NAME` | Service name reported in spans | `adapter.name` from config |
| `OTEL_TRACES_SAMPLER` | Sampler type (`always_on`, `always_off`, `traceidratio`, `parentbased_*`) | `parentbased_always_on` |
| `OTEL_TRACES_SAMPLER_ARG` | Sampling ratio (only used with ratio-based samplers) | `""` |

When no `OTEL_EXPORTER_OTLP_ENDPOINT` is set, traces are written to stdout for local development.

The Helm chart exposes `monitoring.tracing.enabled`, `monitoring.tracing.otlpEndpoint`, `monitoring.tracing.otlpProtocol`, `monitoring.tracing.serviceName`, `monitoring.tracing.sampler`, `monitoring.tracing.samplerArg`, and `monitoring.tracing.propagators` in `values.yaml` which map to these environment variables. For Helm deployment details, see the [Deployment Guide — Tracing](deployment.md#tracing).

## Command-line parameters

The following CLI flags override YAML values:

Named `transports` and `stores` map entries have no dedicated CLI flags; a store
URL can be set from the environment (see [Environment variables](#environment-variables)).

**General**

- `--debug-config` -> `debug_config`
- `--log-level` -> `log.level`
- `--log-format` -> `log.format`
- `--log-output` -> `log.output`

**HyperFleet API**

- `--hyperfleet-api-base-url` -> `clients.hyperfleet_api.base_url`
- `--hyperfleet-api-version` -> `clients.hyperfleet_api.version`
- `--hyperfleet-api-timeout` -> `clients.hyperfleet_api.timeout`
- `--hyperfleet-api-retry` -> `clients.hyperfleet_api.retry_attempts`
- `--hyperfleet-api-retry-backoff` -> `clients.hyperfleet_api.retry_backoff`
- `--hyperfleet-api-base-delay` -> `clients.hyperfleet_api.base_delay`
- `--hyperfleet-api-max-delay` -> `clients.hyperfleet_api.max_delay`

**Broker**

- `--broker-subscription-id` -> `clients.broker.subscription_id`
- `--broker-topic` -> `clients.broker.topic`

**Kubernetes**

- `--kubernetes-api-version` -> `clients.kubernetes.api_version`
- `--kubernetes-kube-config-path` -> `clients.kubernetes.kube_config_path`
- `--kubernetes-qps` -> `clients.kubernetes.qps`
- `--kubernetes-burst` -> `clients.kubernetes.burst`

## Environment variables

All deployment overrides use the `HYPERFLEET_` prefix unless noted.
Task `schema_version` has no environment override.

**General**

- `HYPERFLEET_DEBUG_CONFIG` -> `debug_config`
- `LOG_LEVEL` -> `log.level`
- `LOG_FORMAT` -> `log.format`
- `LOG_OUTPUT` -> `log.output`

**HyperFleet API**

- `HYPERFLEET_API_BASE_URL` -> `clients.hyperfleet_api.base_url`
- `HYPERFLEET_API_VERSION` -> `clients.hyperfleet_api.version`
- `HYPERFLEET_API_CA_FILE` -> `clients.hyperfleet_api.ca_file`
- `HYPERFLEET_API_TIMEOUT` -> `clients.hyperfleet_api.timeout`
- `HYPERFLEET_API_RETRY_ATTEMPTS` -> `clients.hyperfleet_api.retry_attempts`
- `HYPERFLEET_API_RETRY_BACKOFF` -> `clients.hyperfleet_api.retry_backoff`
- `HYPERFLEET_API_BASE_DELAY` -> `clients.hyperfleet_api.base_delay`
- `HYPERFLEET_API_MAX_DELAY` -> `clients.hyperfleet_api.max_delay`
- `HYPERFLEET_API_AUTH_TOKEN_PATH` -> `clients.hyperfleet_api.auth.token_path`
- `HYPERFLEET_API_AUTH_SCHEME` -> `clients.hyperfleet_api.auth.scheme`
- `HYPERFLEET_API_AUTH_TOKEN_CACHE_TTL` -> `clients.hyperfleet_api.auth.token_cache_ttl`

**Broker**

- `HYPERFLEET_BROKER_SUBSCRIPTION_ID` -> `clients.broker.subscription_id`
- `HYPERFLEET_BROKER_TOPIC` -> `clients.broker.topic`

**Kubernetes**

- `HYPERFLEET_KUBERNETES_API_VERSION` -> `clients.kubernetes.api_version`
- `HYPERFLEET_KUBERNETES_KUBE_CONFIG_PATH` -> `clients.kubernetes.kube_config_path`
- `HYPERFLEET_KUBERNETES_QPS` -> `clients.kubernetes.qps`
- `HYPERFLEET_KUBERNETES_BURST` -> `clients.kubernetes.burst`

**Stores**

- `HYPERFLEET_STORES_<NAME>_URL` -> `stores.<name>.url`

`<NAME>` is the store name in upper case with `-` replaced by `_`: for example,
`HYPERFLEET_STORES_REMOTE_STORE_URL` sets `stores.remote-store.url`, which keeps
Redis credentials out of the ConfigMap. The store and its `url` must also appear
in the YAML (a placeholder such as `url: rediss://CHANGE_ME:6379` is enough);
an environment variable cannot add a store or a field the YAML omits.

Legacy broker environment variables (used only if the prefixed version is unset):

- `BROKER_SUBSCRIPTION_ID` -> `clients.broker.subscription_id`
- `BROKER_TOPIC` -> `clients.broker.topic`

## V2 concepts changed

Every task declares `schema_version: "2.0"`. The loader rejects these v1 shapes:

| v1 shape | v2 replacement |
| --- | --- |
| `transport: {client: ...}` object on a resource | `transport: <name>` naming a `transports` entry, or no `transport` for local Kubernetes |
| `nested_discoveries` on a resource | One resource per object, each with its own `discovery` |

The authoring reference lists every removed key and its replacement in
[Concepts changed in v2](adapter-authoring-reference.md#concepts-changed-in-v2).
