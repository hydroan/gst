package router_test

import (
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/stretchr/testify/require"
)

// TestMetricsAreServedWithoutCredentials pins the contract router.Init
// documents where it mounts the endpoint: a scraper holds no account here, so
// nothing is asked of it, and what keeps the endpoint private is the
// deployment's network rather than this process.
func TestMetricsAreServedWithoutCredentials(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/metrics", nil)
	require.NoError(t, err)

	rsp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer rsp.Body.Close()

	require.Equal(t, http.StatusOK, rsp.StatusCode)
}

// TestMetricsDescribeTheBuildTheConfigurationNames pins gst_build_info: the
// endpoint serves one series of it, always 1, labeled with the version, the
// revision and the branch the configuration names for the application — the
// branch being the one TestMain sets, which no build records — with the
// version of Go, the system and the architecture the binary was built for,
// and with its build tags.
func TestMetricsDescribeTheBuildTheConfigurationNames(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/metrics", nil)
	require.NoError(t, err)
	rsp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer rsp.Body.Close()
	body, err := io.ReadAll(rsp.Body)
	require.NoError(t, err)

	var served []string
	for line := range strings.SplitSeq(string(body), "\n") {
		if strings.HasPrefix(line, "gst_build_info{") {
			served = append(served, line)
		}
	}
	require.Equal(t, []string{fmt.Sprintf(
		`gst_build_info{branch="release-sample",goarch=%q,goos=%q,goversion=%q,revision=%q,tags=%q,version=%q} 1`,
		runtime.GOARCH, runtime.GOOS, runtime.Version(),
		config.App.AppInfo.GitCommit, strings.Join(config.App.AppInfo.BuildTags, ","), config.App.AppInfo.Version,
	)}, served)
}

// TestMetricsAreServedAsOpenMetricsToAScraperThatAcceptsIt pins the formats of
// the endpoint: a scraper that accepts OpenMetrics, which holds the exemplars
// the text format of Prometheus leaves out, is answered in it, and one that
// says nothing of what it accepts is answered in the text format.
func TestMetricsAreServedAsOpenMetricsToAScraperThatAcceptsIt(t *testing.T) {
	scrape := func(accept string) (contentType, body string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/metrics", nil)
		require.NoError(t, err)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		rsp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer rsp.Body.Close()
		content, err := io.ReadAll(rsp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rsp.StatusCode)
		return rsp.Header.Get("Content-Type"), string(content)
	}

	contentType, body := scrape("application/openmetrics-text; version=1.0.0")
	require.True(t, strings.HasPrefix(contentType, "application/openmetrics-text"), contentType)
	require.True(t, strings.HasSuffix(body, "# EOF\n"), "an OpenMetrics exposition ends with its end mark")

	contentType, body = scrape("")
	require.True(t, strings.HasPrefix(contentType, "text/plain"), contentType)
	require.NotContains(t, body, "# EOF")
}
