package testutil

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/hydroan/gst/bootstrap"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/grpcserver" //nolint:depguard // The test support starts the listeners a test runs against.
	"github.com/hydroan/gst/internal/testutil/testcontainer"
	"github.com/hydroan/gst/internal/testutil/testlog"
)

// Server declares what a test package needs before its tests can run. Every
// field is optional: the zero value prepares the framework defaults, which is
// an sqlite database and no cache, and registers nothing.
type Server struct {
	// Database selects which database the tests run against. It defaults to
	// config.DBSqlite, the framework default, which needs no container.
	Database config.DBType

	// Redis prepares a redis container and points the framework at it. Modules
	// that keep sessions or cache entries need it.
	Redis bool

	// Clickhouse prepares a clickhouse database and points the framework
	// provider at it, next to whatever Database selects: clickhouse is an
	// analytical instance beside the default database, never a replacement
	// for it. Tests reach it through config.App.Clickhouse or the provider.
	Clickhouse bool

	// Kafka prepares a kafka container and points the framework provider at
	// it. Tests reach it through config.App.Kafka or the provider.
	Kafka bool

	// RocketMQ prepares a rocketmq container and points the framework
	// provider at it. Tests reach it through config.App.RocketMQ or the
	// provider.
	RocketMQ bool

	// Elasticsearch prepares an elasticsearch container and points the
	// framework provider at it. Tests reach it through
	// config.App.Elasticsearch or the provider.
	Elasticsearch bool

	// Minio prepares a minio bucket and points the framework provider at
	// it. Tests reach it through config.App.Minio or the provider.
	Minio bool

	// Register registers the modules under test. It runs before the framework
	// bootstraps, which is where module registration belongs. Registration
	// mirrors the framework's Register style and reports nothing.
	Register func()

	// Routes registers routes that need a bootstrapped framework, such as the
	// generated router.Init of a project — which the field accepts directly:
	// Routes: router.Init. It runs after the bootstrap and before Seed; a
	// returned error fails the test setup.
	Routes func() error

	// Seed plants baseline rows such as a root account. It runs after Routes,
	// once the framework is up and the database is reachable, but before the
	// server starts serving, so no request can observe a half prepared state.
	// A returned error fails the test setup.
	Seed func() error
}

// Run prepares what s declares, starts the test server, runs the tests and
// releases everything afterwards. The server listens for HTTP at BaseURL
// and, when the test binary registered gRPC services — a project's
// generated pb package registers them when imported, the way main.go
// imports it — for gRPC at GRPCTarget. It is the whole body of a test
// package's TestMain:
//
//	func TestMain(m *testing.M) {
//		testutil.Run(m, testutil.Server{
//			Database: config.DBMySQL,
//			Redis:    true,
//			Register: func() { iam.Register() },
//			Routes:   router.Init,
//		})
//	}
//
// Run returns once the tests have run and everything is released, so a
// call TestMain defers runs; the test binary then exits with the result of
// the tests, which testing hands to os.Exit itself once TestMain returns. A
// setup that fails panics, which ends the binary after what came up before
// it is released.
func Run(m *testing.M, s Server) {
	release, afterMigrate, err := s.prepare()
	defer release()
	if err != nil {
		panic(err)
	}

	if s.Register != nil {
		s.Register()
	}
	if err := bootstrap.Bootstrap(); err != nil {
		panic(err)
	}
	// The bootstrap has migrated, so the schema is now what a later binary can
	// start from. Publishing here rather than earlier is what keeps a template
	// made of the tables the migration itself produced.
	afterMigrate()
	if s.Routes != nil {
		if err := s.Routes(); err != nil {
			panic(err)
		}
	}
	if s.Seed != nil {
		if err := s.Seed(); err != nil {
			panic(err)
		}
	}

	go func() {
		if err := bootstrap.Run(); err != nil {
			panic(err)
		}
	}()
	mustWaitForServer()
	// The gRPC listener comes up beside the HTTP one only when a service
	// was registered; without one the framework opens none.
	if grpcserver.HasServices() {
		mustWaitForGRPC()
	}

	m.Run()
}

// setupKafka, setupRocketMQ and setupElasticsearch start the services whose
// container every test binary starts afresh, a broker or a cluster that takes
// a quarter of a minute to come up. The package's tests replace them to check
// what prepare does with a setup without waiting for one; the setups
// themselves are tested against real containers in the testcontainer package.
var (
	setupKafka         = testcontainer.SetupKafka
	setupRocketMQ      = testcontainer.SetupRocketMQ
	setupElasticsearch = testcontainer.SetupElasticsearch
)

// prepare sets up the backing services and the shared test configuration,
// returning the function that releases them and the one to run once the
// framework has migrated the database. The releases are collected as they
// succeed, so the returned function undoes whatever was already prepared even
// when a later step fails.
func (s Server) prepare() (release func(), afterMigrate func(), err error) {
	var releases []func()
	release = func() {
		for _, done := range slices.Backward(releases) {
			done()
		}
	}

	// Every early return hands back a no-op hook: nothing was migrated, so
	// there is nothing to publish.
	afterMigrate = func() {}

	// The logs of the run go to a directory of their own, out of the test
	// output and the package source tree.
	_, releaseLogs, err := testlog.ToTempDir()
	if err != nil {
		return release, afterMigrate, err
	}
	releases = append(releases, func() {
		if releaseErr := releaseLogs(); releaseErr != nil {
			reportReleaseFailure("log directory", releaseErr)
		}
	})
	listenOnFreePort()

	cleanDatabase, publishTemplate, err := testcontainer.SetupDatabase(s.Database)
	if err != nil {
		return release, afterMigrate, err
	}
	afterMigrate = publishTemplate
	releases = append(releases, func() {
		if releaseErr := cleanDatabase(); releaseErr != nil {
			reportReleaseFailure("database", releaseErr)
		}
	})

	if s.Redis {
		cleanCache, err := testcontainer.SetupRedis()
		if err != nil {
			return release, afterMigrate, err
		}
		releases = append(releases, func() {
			if releaseErr := cleanCache(); releaseErr != nil {
				reportReleaseFailure("cache", releaseErr)
			}
		})
	}

	if s.Clickhouse {
		cfg, cleanAnalytical, err := testcontainer.SetupClickhouse()
		if err != nil {
			return release, afterMigrate, err
		}
		releases = append(releases, func() {
			if releaseErr := cleanAnalytical(); releaseErr != nil {
				reportReleaseFailure("clickhouse", releaseErr)
			}
		})
		// SetupClickhouse hands the connection back instead of touching the
		// environment; exporting it is this server's decision, so the
		// bootstrap reads the prepared instance from the config like the
		// other services.
		testcontainer.ApplyConfigToEnv(cfg)
	}

	if s.Kafka {
		cleanBroker, err := setupKafka()
		if err != nil {
			return release, afterMigrate, err
		}
		releases = append(releases, func() {
			if releaseErr := cleanBroker(); releaseErr != nil {
				reportReleaseFailure("kafka", releaseErr)
			}
		})
	}

	if s.RocketMQ {
		cleanBroker, err := setupRocketMQ()
		if err != nil {
			return release, afterMigrate, err
		}
		releases = append(releases, func() {
			if releaseErr := cleanBroker(); releaseErr != nil {
				reportReleaseFailure("rocketmq", releaseErr)
			}
		})
	}

	if s.Elasticsearch {
		cleanCluster, err := setupElasticsearch()
		if err != nil {
			return release, afterMigrate, err
		}
		releases = append(releases, func() {
			if releaseErr := cleanCluster(); releaseErr != nil {
				reportReleaseFailure("elasticsearch", releaseErr)
			}
		})
	}

	if s.Minio {
		cleanBucket, err := testcontainer.SetupMinio()
		if err != nil {
			return release, afterMigrate, err
		}
		releases = append(releases, func() {
			if releaseErr := cleanBucket(); releaseErr != nil {
				reportReleaseFailure("minio", releaseErr)
			}
		})
	}

	return release, afterMigrate, nil
}

// reportReleaseFailure reports that a prepared service could not be released.
// A release runs once the tests are over, so there is no test left to fail;
// what a leaked container needs is to be visible.
func reportReleaseFailure(name string, err error) {
	fmt.Fprintf(os.Stderr, "failed to release the test %s: %v\n", name, err)
}
