package router

import (
	"context"
	"fmt"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/require"
)

// withRoutesReadyHooks gives the test a hook registry of its own, one whose
// hooks have not run, and restores the process's afterwards.
func withRoutesReadyHooks(t *testing.T) {
	t.Helper()

	routesReadyMu.Lock()
	saved, ran := routesReadyHooks, routesReadyRan
	routesReadyHooks, routesReadyRan = nil, false
	routesReadyMu.Unlock()
	t.Cleanup(func() {
		routesReadyMu.Lock()
		routesReadyHooks, routesReadyRan = saved, ran
		routesReadyMu.Unlock()
	})
}

// TestRoutesReadyHooksRunOnTheContextAndStopWithIt proves the hooks run on
// the context they are handed and a stop reaches them before as well as
// during one: a hook sees the very context, and once it has ended no further
// hook starts and the reason it ended is what comes back.
func TestRoutesReadyHooksRunOnTheContextAndStopWithIt(t *testing.T) {
	withRoutesReadyHooks(t)

	type key struct{}
	ctx, stop := context.WithCancelCause(context.WithValue(context.Background(), key{}, "sample"))
	var ran []string
	OnRoutesReady(func(ctx context.Context, _ map[string][]string) error {
		ran = append(ran, fmt.Sprint(ctx.Value(key{})))
		stop(errors.New("sample stop"))
		return nil
	})
	OnRoutesReady(func(context.Context, map[string][]string) error {
		ran = append(ran, "second")
		return nil
	})

	err := RunRoutesReadyHooks(ctx)
	require.ErrorContains(t, err, "sample stop")
	require.Equal(t, []string{"sample"}, ran, "no hook starts once the context has ended")
}

// TestOnRoutesReadyOnceTheHooksRanPanics pins that a hook registered once the
// hooks have run is a programming error reported at once rather than dropped
// quietly: nothing is left to run it.
func TestOnRoutesReadyOnceTheHooksRanPanics(t *testing.T) {
	withRoutesReadyHooks(t)

	require.NoError(t, RunRoutesReadyHooks(context.Background()))

	require.PanicsWithValue(t, "router: OnRoutesReady after the hooks ran; register hooks in package init functions", func() {
		OnRoutesReady(func(context.Context, map[string][]string) error { return nil })
	})
}
