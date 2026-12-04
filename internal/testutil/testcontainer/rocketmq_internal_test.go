package testcontainer

import (
	"net"
	"os"
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/stretchr/testify/require"
)

// TestSetupRocketMQOnTheHighestPort runs beside the other tests starting a
// container of their own: each spends its time waiting on its service to come
// up, and none shares anything with the others. It proves the broker comes up
// listening on the highest port: the broker derives its other ports from the
// one it listens on unless the configuration pins them, and the highest port
// leaves no room above it for the HA port (see rocketmqBrokerConf).
// SetupRocketMQ returns once the broker has registered with the name server,
// so a broker that fails to come up fails it. That a client reaches the broker
// at the address it announces is proved by TestSetupRocketMQ in
// internal/integration/testcontainer: the tests of every project build this
// package, and a client imported here would put its module in their go.sum.
func TestSetupRocketMQOnTheHighestPort(t *testing.T) {
	t.Parallel()
	isolateEnvInParallel(t, config.ROCKETMQ_NAME_SERVER_ADDRS, config.ROCKETMQ_ENABLED)

	const highest = "127.0.0.1:65535"
	probe, err := net.Listen("tcp", highest)
	if err != nil {
		t.Skipf("%s is taken on this host: %v", highest, err)
	}
	require.NoError(t, probe.Close())
	saved := rocketmqBrokerListenAddress
	rocketmqBrokerListenAddress = highest
	t.Cleanup(func() { rocketmqBrokerListenAddress = saved })

	cleanup, err := SetupRocketMQ()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	require.NotEmpty(t, os.Getenv(config.ROCKETMQ_NAME_SERVER_ADDRS))
	require.Equal(t, "true", os.Getenv(config.ROCKETMQ_ENABLED))
}
