package testcontainer_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/testutil/testcontainer"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// TestSetupKafka proves a client talks to the broker SetupKafka starts at the
// address it publishes: a produce-consume round trip is what proves the
// advertised listener points back at the mapped port, where a bare dial would
// pass on a broker no client could actually talk to.
func TestSetupKafka(t *testing.T) {
	// SetupKafka publishes the broker through the environment; t.Setenv puts
	// back what the variables held once the test is over.
	t.Setenv(config.KAFKA_BROKERS, os.Getenv(config.KAFKA_BROKERS))
	t.Setenv(config.KAFKA_ENABLED, os.Getenv(config.KAFKA_ENABLED))

	cleanup, err := testcontainer.SetupKafka()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	brokers := os.Getenv(config.KAFKA_BROKERS)
	require.NotEmpty(t, brokers)
	require.Equal(t, "true", os.Getenv(config.KAFKA_ENABLED))

	client, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(brokers, ",")...),
		kgo.ConsumeTopics("sample"),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = kadm.NewClient(client).CreateTopic(ctx, 1, 1, nil, "sample")
	require.NoError(t, err)
	require.NoError(t, client.ProduceSync(ctx, &kgo.Record{Topic: "sample", Value: []byte("value")}).FirstErr())

	fetches := client.PollFetches(ctx)
	require.NoError(t, fetches.Err())
	records := fetches.Records()
	require.Len(t, records, 1)
	require.Equal(t, "value", string(records[0].Value))
}
