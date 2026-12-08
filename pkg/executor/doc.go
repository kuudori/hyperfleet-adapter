// Package executor runs a HyperFleet task config against an event payload
// without a broker, HyperFleet API client, or deployment config. This is a v0
// API and may change in future v0 releases.
//
// See [Executor.Run] for error handling and [Result] for pipeline outcomes.
//
// # Transport registry
//
// Task configs from [LoadTaskConfig] use only [KubernetesTransport]. Register
// an [Entry] under that exact key; [New] copies the [Registry] without
// normalizing keys. An [Entry] Target function can still route each call.
//
// # Defaults and observability
//
// [New] runs with no environment variables, run-time file system, or HyperFleet
// API client. Task configs with an api_call or a file parameter fail [New].
// Logs go to [log/slog.Default] and spans come from the global OpenTelemetry
// TracerProvider; the host configures both.
//
// [New] registers and records no metrics without [WithMetricsRegisterer].
//
// # Usage
//
//	cfg, err := executor.LoadTaskConfig(ctx, taskYAML)
//	if err != nil {
//	    return err
//	}
//	k8s, err := executor.NewKubernetesTransport(ctx, restCfg)
//	if err != nil {
//	    return err
//	}
//	exec, err := executor.New(cfg, executor.Registry{
//	    executor.KubernetesTransport: {Client: k8s},
//	})
//	if err != nil {
//	    return err
//	}
//	res, err := exec.Run(ctx, payload)
//	if err != nil {
//	    return err // unattempted or interrupted
//	}
//	if res.Status == executor.StatusFailed {
//	    return fmt.Errorf("pipeline failed: %v", res.Errors)
//	}
package executor
