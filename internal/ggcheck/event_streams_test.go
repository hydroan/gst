package ggcheck_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hydroan/gst/internal/ggcheck"
)

// eventStreamsModel declares Entry, served over HTTP alone, with the actions
// the cases of the check need: a Create, an SSE and an Export, each with a
// service.
const eventStreamsModel = `package model

import (
	"github.com/hydroan/gst/dsl"
	"github.com/hydroan/gst/model"
)

type Entry struct {
	Name string ` + "`" + `json:"name"` + "`" + `

	model.Base
}

func (Entry) TableName() string { return "entries" }

func (Entry) Design() {
	dsl.Migrate()
	dsl.Endpoint("entries")
	dsl.Create(func() {
		dsl.Service()
	})
	dsl.SSE(func() {
		dsl.Service()
	})
	dsl.Export(func() {
		dsl.Service()
	})
}
`

// eventStreamsCreate is the Create service of Entry the cases start from: it
// opens no stream.
const eventStreamsCreate = `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"tmpapp/model"
)

type Creator struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (c *Creator) Create(ctx *gst.ServiceContext, entry *model.Entry) (*model.Entry, error) {
	return entry, nil
}
`

// eventStreamsRender is the helper the SSE service of Entry opens its stream
// in.
const eventStreamsRender = `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/sse"
)

func render(ctx *gst.ServiceContext) error {
	return sse.Serve(ctx, func(conn *sse.Conn) error { return nil })
}
`

// TestEventStreamsFlagsServeOutsideAnSSEAction pins what the check reports
// and what it leaves alone. A call of sse.Serve is reported at its line when
// the service of an action other than SSE reaches it: from the service
// method, from a hook of the service type in another file, from the helper
// the SSE service opens its stream in, from an Export service, in a model
// served over gRPC as well, and under the name the file imports the package
// by. Left alone are the SSE service and the helper only it reaches, a
// method of another type sharing the name of one reached, and a local
// variable named like the package. A file of the service package the parser
// refuses is reported once.
func TestEventStreamsFlagsServeOutsideAnSSEAction(t *testing.T) {
	violation := func(path, source, call, action string) string {
		return fmt.Sprintf("%s:%d: calls %s from the %s action of the model Entry; only the service of an SSE action opens an event stream, so declare the stream as an SSE action",
			path, sourceLine(t, source, call), call, action)
	}
	serving := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"github.com/hydroan/gst/sse"
	"tmpapp/model"
)

type Creator struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (c *Creator) Create(ctx *gst.ServiceContext, entry *model.Entry) (*model.Entry, error) {
	return entry, sse.Serve(ctx, func(conn *sse.Conn) error { return nil })
}
`
	rendering := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"tmpapp/model"
)

type Creator struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (c *Creator) Create(ctx *gst.ServiceContext, entry *model.Entry) (*model.Entry, error) {
	return entry, render(ctx)
}
`
	hooks := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/sse"
	"tmpapp/model"
)

func (c *Creator) CreateAfter(ctx *gst.ServiceContext, entry *model.Entry) error {
	return sse.Serve(ctx, func(conn *sse.Conn) error { return nil })
}
`
	export := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"github.com/hydroan/gst/sse"
	"tmpapp/model"
)

type Exporter struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (e *Exporter) Export(ctx *gst.ServiceContext) ([]byte, error) {
	return nil, sse.Serve(ctx, func(conn *sse.Conn) error { return nil })
}
`
	aliased := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	events "github.com/hydroan/gst/sse"
	"tmpapp/model"
)

type Creator struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (c *Creator) Create(ctx *gst.ServiceContext, entry *model.Entry) (*model.Entry, error) {
	return entry, events.Serve(ctx, func(conn *events.Conn) error { return nil })
}
`
	shadowed := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"github.com/hydroan/gst/sse"
	"tmpapp/model"
)

type Creator struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

type spy struct{}

func (spy) Serve() error { return nil }

func greet(conn *sse.Conn) error { return conn.Send(sse.Event{Event: "greeting"}) }

func (c *Creator) Create(ctx *gst.ServiceContext, entry *model.Entry) (*model.Entry, error) {
	sse := spy{}
	return entry, sse.Serve()
}
`
	sending := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"tmpapp/model"
)

type Creator struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (c *Creator) Create(ctx *gst.ServiceContext, entry *model.Entry) (*model.Entry, error) {
	c.send(ctx)
	return entry, nil
}
`
	sends := `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/sse"
)

func (c *Creator) send(ctx *gst.ServiceContext) { _ = ctx.Param("id") }

func (s *Streamer) send(ctx *gst.ServiceContext) error {
	return sse.Serve(ctx, func(conn *sse.Conn) error { return nil })
}
`
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name: "the SSE service and the helper only it reaches",
			want: nil,
		},
		{
			name:  "the service method of another action",
			files: map[string]string{"service/entry/create.go": serving},
			want:  []string{violation("service/entry/create.go", serving, "sse.Serve", "Create")},
		},
		{
			name:  "a hook of the service type in another file",
			files: map[string]string{"service/entry/create_hooks.go": hooks},
			want:  []string{violation("service/entry/create_hooks.go", hooks, "sse.Serve", "Create")},
		},
		{
			name:  "the helper the SSE service opens its stream in",
			files: map[string]string{"service/entry/create.go": rendering},
			want:  []string{violation("service/entry/render.go", eventStreamsRender, "sse.Serve", "Create")},
		},
		{
			name:  "an Export service",
			files: map[string]string{"service/entry/export.go": export},
			want:  []string{violation("service/entry/export.go", export, "sse.Serve", "Export")},
		},
		{
			name:  "a model served over gRPC as well",
			files: map[string]string{"model/entry.go": grpcCheckModel, "service/entry/create.go": serving},
			want:  []string{violation("service/entry/create.go", serving, "sse.Serve", "Create")},
		},
		{
			name:  "the package under an alias",
			files: map[string]string{"service/entry/create.go": aliased},
			want:  []string{violation("service/entry/create.go", aliased, "events.Serve", "Create")},
		},
		{
			name:  "a method of another type sharing the name of one reached",
			files: map[string]string{"service/entry/create.go": sending, "service/entry/send.go": sends},
			want:  nil,
		},
		{
			name:  "a local named like the package",
			files: map[string]string{"service/entry/create.go": shadowed},
			want:  nil,
		},
		{
			name:  "a file the parser refuses",
			files: map[string]string{"service/entry/broken.go": "package entry\n\nfunc {\n"},
			want:  []string{"service/entry/broken.go:3:6: expected 'IDENT', found '{'"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectDir := t.TempDir()
			t.Chdir(projectDir)
			writeCheckFile(t, filepath.Join(projectDir, "go.mod"), "module tmpapp\n\ngo 1.26\n")
			writeCheckFile(t, filepath.Join(projectDir, "model", "entry.go"), eventStreamsModel)
			writeCheckFile(t, filepath.Join(projectDir, "service", "entry", "create.go"), eventStreamsCreate)
			writeCheckFile(t, filepath.Join(projectDir, "service", "entry", "render.go"), eventStreamsRender)
			writeCheckFile(t, filepath.Join(projectDir, "service", "entry", "sse.go"), `package entry

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
	"tmpapp/model"
)

type Streamer struct {
	service.Base[*model.Entry, *model.Entry, *model.Entry]
}

func (s *Streamer) SSE(ctx *gst.ServiceContext) error {
	return render(ctx)
}
`)
			for path, content := range tt.files {
				writeCheckFile(t, filepath.Join(projectDir, filepath.FromSlash(path)), content)
			}

			violations := runCheck(ggcheck.EventStreams)

			slices.Sort(violations)
			if !slices.Equal(violations, tt.want) {
				t.Fatalf("violations = %#v, want %#v", violations, tt.want)
			}
		})
	}
}
