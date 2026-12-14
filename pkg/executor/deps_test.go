package executor_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// deniedDependencies lists the module-path prefixes that pkg/executor must not
// reach. Other modules embed the executor (test/consumer is one), and one new
// import can add hundreds of packages to their builds.
//
// Viper is not listed: pkg/executor reaches it through internal/configloader.
var deniedDependencies = []struct {
	prefix string
	reason string
}{
	{
		prefix: "github.com/openshift-online/maestro",
		reason: "Maestro transport belongs outside the executor",
	},
	{
		prefix: "github.com/openshift-online/ocm-sdk-go",
		reason: "OpenShift Cluster Manager clients belong outside the executor",
	},
	{
		// This allows work/v1 types from open-cluster-management.io/api if needed.
		prefix: "open-cluster-management.io/sdk-go",
		reason: "OCM SDK: transports stay outside the executor since HYPERFLEET-1686",
	},
	{
		prefix: "github.com/openshift-hyperfleet/hyperfleet-broker",
		reason: "broker client: only cmd/adapter uses it",
	},
	{
		prefix: "github.com/cloudevents/sdk-go",
		reason: "CloudEvent handling moved out of the executor in HYPERFLEET-1687",
	},
	{
		prefix: "go.opentelemetry.io/otel/exporters/otlp",
		reason: "OTLP exporters: pkg/telemetry sets them up for the adapter binary",
	},
}

// loadImportGraph runs go list -deps -json in this package's directory. It
// returns the import graph and the root package (the one with DepOnly=false).
func loadImportGraph(t *testing.T) (map[string][]string, string) {
	t.Helper()

	cmd := exec.Command("go", "list", "-deps", "-json", ".")
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			t.Fatalf("go list -deps -json . failed: %v\n%s", err, ee.Stderr)
		}
		t.Fatalf("go list -deps -json . failed: %v", err)
	}

	graph := make(map[string][]string)
	root := ""
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			ImportPath string
			Imports    []string
			DepOnly    bool
		}
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decoding go list output: %v", err)
		}
		graph[pkg.ImportPath] = pkg.Imports
		if !pkg.DepOnly {
			root = pkg.ImportPath
		}
	}

	if len(graph) == 0 {
		t.Fatal("go list -deps -json . returned no packages")
	}
	if root == "" {
		t.Fatal("go list -deps -json . returned no root package (DepOnly=false)")
	}
	return graph, root
}

// hasDeniedPrefix reports whether pkg is the denied prefix itself or a package
// under it, at a path-segment boundary.
func hasDeniedPrefix(pkg, prefix string) bool {
	return pkg == prefix || strings.HasPrefix(pkg, prefix+"/")
}

// chainTo rebuilds the import chain from the root to pkg by following the
// BFS parents.
func chainTo(parent map[string]string, pkg string) []string {
	chain := []string{}
	for p := pkg; p != ""; p = parent[p] {
		chain = append(chain, p)
	}
	slices.Reverse(chain)
	return chain
}

func TestDeniedDependencies(t *testing.T) {
	graph, root := loadImportGraph(t)

	// Breadth-first walk from the root, recording each package's parent on
	// first visit. order preserves the visit order, so the first matching
	// package below is the one closest to the root.
	parent := map[string]string{root: ""}
	order := []string{}
	queue := []string{root}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		order = append(order, pkg)
		for _, imp := range graph[pkg] {
			if _, seen := parent[imp]; !seen {
				parent[imp] = pkg
				queue = append(queue, imp)
			}
		}
	}

	// Check that the walk reaches a known transitive dependency through configloader.
	if _, ok := parent["github.com/spf13/viper"]; !ok {
		t.Fatalf("incomplete import graph from %s: expected to reach github.com/spf13/viper", root)
	}

	for _, denied := range deniedDependencies {
		for _, pkg := range order {
			if !hasDeniedPrefix(pkg, denied.prefix) {
				continue
			}
			t.Errorf("%s is reachable from %s (%s):\n  %s",
				pkg, root, denied.reason,
				strings.Join(chainTo(parent, pkg), "\n  -> "))
			break
		}
	}
}
