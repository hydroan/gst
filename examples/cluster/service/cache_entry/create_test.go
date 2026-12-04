package cacheentry_test

import (
	"os"
	"testing"

	// The application registers its models, services, jobs, leader work,
	// locks, interceptors and gRPC services through the init of these
	// packages, exactly as main.go imports them.
	_ "cluster/component"
	_ "cluster/configx"
	_ "cluster/cronjob"
	_ "cluster/interceptor"
	"cluster/internal/testsupport"
	_ "cluster/leader"
	_ "cluster/lock"
	_ "cluster/middleware"
	"cluster/model"
	_ "cluster/module"
	"cluster/pb"
	"cluster/router"
	_ "cluster/service"

	"github.com/hydroan/gst/config"
	gstgrpc "github.com/hydroan/gst/grpc"
	"github.com/hydroan/gst/testutil"
	"github.com/hydroan/gst/testutil/iamtest"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	// The iam module seeds the root account the tests log in as, with the
	// password the environment names.
	os.Setenv("IAM_ROOT_PASSWORD", testsupport.RootPassword)
	testutil.Run(m, testutil.Server{
		Database: config.DBMySQL,
		Redis:    true,
		Kafka:    true,
		Routes:   router.Init,
	})
}

// TestCreateCachesTheEntry proves the write path of the replicated cache,
// over HTTP and over the CreateCacheEntry rpc alike: the entry lands in the
// store of the replica that answered, which is what its peers then catch up
// with. The propagation between replicas is what the deployment scenarios
// in the README check; one process can only show that the entry was cached
// at all.
func TestCreateCachesTheEntry(t *testing.T) {
	ctx := gstgrpc.WithBearer(t.Context(), iamtest.GRPCSession(t, testsupport.Root))
	t.Run("over HTTP", func(t *testing.T) {
		cli := iamtest.Login(t, testsupport.Root).Client

		rsp, err := cli.Post[model.CacheEntryCreateRsp](ctx, "/api/cache_entries", model.CacheEntryReq{Key: "created-key", Value: "created-value"})
		require.NoError(t, err)
		require.Equal(t, "created-key", rsp.Key)
		require.NotEmpty(t, rsp.Replica, "the reply names the replica that cached the entry")

		read, err := cli.Get[model.CacheEntryGetRsp](ctx, "/api/cache_entries/created-key")
		require.NoError(t, err)
		require.True(t, read.Found, "the entry is in the store of the replica that wrote it")
		require.Equal(t, "created-value", read.Value)
	})

	t.Run("over gRPC", func(t *testing.T) {
		entries := pb.NewCacheEntryServiceClient(testutil.NewGRPCClient(t))

		rsp, err := entries.CreateCacheEntry(ctx, &pb.CreateCacheEntryRequest{Payload: &pb.CacheEntryReq{Key: "created-over-grpc", Value: "created-value"}})
		require.NoError(t, err)
		require.Equal(t, "created-over-grpc", rsp.GetResult().GetKey())
		require.NotEmpty(t, rsp.GetResult().GetReplica())

		read, err := entries.GetCacheEntry(ctx, &pb.GetCacheEntryRequest{Id: "created-over-grpc"})
		require.NoError(t, err)
		require.True(t, read.GetResult().GetFound(), "the entry is in the store of the replica that wrote it")
		require.Equal(t, "created-value", read.GetResult().GetValue())
	})
}
