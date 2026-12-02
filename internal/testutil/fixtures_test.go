package testutil_test

import (
	"context"
	"testing"

	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/grpcserver"
	"github.com/hydroan/gst/internal/interceptor"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/tenant"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"gorm.io/gorm"
)

// SampleRecord is the neutral database model the assertion helpers are tested
// against. It keeps the base default of soft deletion so the soft-delete
// assertions have a kept row to find.
type SampleRecord struct {
	Name string
	Tag  string

	model.Base
}

func (r *SampleRecord) TableName() string { return "testutil_sample_records" }

// createSampleRecord seeds one sample row and returns it. Callers keep names
// unique to their test so the shared table stays free of cross-test matches,
// and the row is purged once the test ends, so a repeated run (go test -count)
// finds the table as the first run did.
func createSampleRecord(t *testing.T, name, tag string) *SampleRecord {
	t.Helper()

	record := &SampleRecord{Name: name, Tag: tag}
	record.SetID()
	require.NoError(t, database.Database[*SampleRecord](t.Context()).Create(record))
	t.Cleanup(func() {
		// The test context is done by the time cleanups run, and the test
		// may have deleted the row itself.
		ctx := context.WithoutCancel(t.Context())
		require.NoError(t, database.Database[*SampleRecord](ctx).WithPurge(true).WithAllowMissing().Delete(record))
	})
	return record
}

// otherTenant is the tenant ZeroValueRecord rows are filed under: none of the
// assertions runs in it unless it asks.
const otherTenant = "other"

// ZeroValueRecord soft-deletes the way gorm's zeroValue tag declares it: a
// live row holds the zero value in its soft-delete column, which the column
// default supplies, instead of NULL. Its rows are filed under otherTenant, so
// a read scoped to the caller's tenant does not see them at all.
type ZeroValueRecord struct {
	Name string

	tenant.Scope
	DeletedAt gorm.DeletedAt `gorm:"zeroValue:1970-01-01 00:00:00;default:'1970-01-01 00:00:00'" json:"-" query:"-" url:"-"`

	model.Base
}

func (r *ZeroValueRecord) TableName() string { return "testutil_zero_value_records" }

// createZeroValueRecord seeds one live ZeroValueRecord under otherTenant and
// returns it; the row is purged once the test ends.
func createZeroValueRecord(t *testing.T, name string) *ZeroValueRecord {
	t.Helper()

	record := &ZeroValueRecord{Name: name}
	record.SetID()
	require.NoError(t, database.Database[*ZeroValueRecord](tenant.NewContext(t.Context(), otherTenant)).Create(record))
	t.Cleanup(func() {
		ctx := tenant.NewContext(context.WithoutCancel(t.Context()), otherTenant)
		require.NoError(t, database.Database[*ZeroValueRecord](ctx).WithPurge(true).WithAllowMissing().Delete(record))
	})
	return record
}

// probeMethod is the one rpc of the probe gRPC service the test server
// serves: gst.test.Probe/Ping, public, answering an empty message.
const probeMethod = "/gst.test.Probe/Ping"

// registerProbeService registers the probe service with the gRPC server the
// way a project's generated pb/pb.gen.go registers its services, so that
// Run brings the gRPC listener up for this test binary: its one rpc runs
// the server's interceptors first, the way the code the protobuf plugin
// generates does, and answers an empty message.
func registerProbeService() {
	ping := grpc.MethodDesc{
		MethodName: "Ping",
		Handler: func(_ any, ctx context.Context, dec func(any) error, unary grpc.UnaryServerInterceptor) (any, error) {
			in := new(emptypb.Empty)
			if err := dec(in); err != nil {
				return nil, err
			}
			handler := func(context.Context, any) (any, error) { return &emptypb.Empty{}, nil }
			return unary(ctx, in, &grpc.UnaryServerInfo{FullMethod: probeMethod}, handler)
		},
	}
	grpcserver.Register(func(r grpc.ServiceRegistrar) {
		r.RegisterService(&grpc.ServiceDesc{
			ServiceName: "gst.test.Probe",
			HandlerType: (*any)(nil),
			Methods:     []grpc.MethodDesc{ping},
			Metadata:    "gst/test/probe.proto",
		}, nil)
	}, interceptor.Method{Name: probeMethod, Public: true})
}
