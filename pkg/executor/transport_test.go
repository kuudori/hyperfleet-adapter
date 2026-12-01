package executor_test

import (
	"testing"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestNewKubernetesTransport(t *testing.T) {
	_, err := executor.NewKubernetesTransport(t.Context(), nil)
	require.Error(t, err)

	client, err := executor.NewKubernetesTransport(t.Context(), &rest.Config{
		Host: "https://127.0.0.1:1",
	})
	require.NoError(t, err)
	assert.NotNil(t, client)
}
