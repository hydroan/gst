package module

import (
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
)

var _ gst.Module[*model.Empty, *model.Empty, *model.Empty] = &Wrapper[*model.Empty, *model.Empty, *model.Empty]{}

// Wrapper is a Module put together from its parts: the route it serves,
// whether its routes are public, and the service behind them. The id of a
// resource is read from the route parameter apiaction.ParamID.
type Wrapper[M gst.Model, REQ gst.Request, RSP gst.Response] struct {
	route  string
	public bool
	svc    gst.Service[M, REQ, RSP]
}

func (w *Wrapper[M, REQ, RSP]) Service() gst.Service[M, REQ, RSP] {
	if w.svc != nil {
		return w.svc
	}
	return &service.Base[M, REQ, RSP]{}
}

func (w *Wrapper[M, REQ, RSP]) Route() string {
	return w.route
}

func (w *Wrapper[M, REQ, RSP]) Public() bool {
	return w.public
}

func (w *Wrapper[M, REQ, RSP]) Param() string {
	return apiaction.ParamID
}

// NewWrapper returns a Module serving route. public reports whether the
// routes are served without authentication; svc is the service behind them,
// a service.Base when none is given.
func NewWrapper[M gst.Model, REQ gst.Request, RSP gst.Response](route string, public bool, svc ...gst.Service[M, REQ, RSP]) gst.Module[M, REQ, RSP] {
	var serviceImpl gst.Service[M, REQ, RSP]
	if len(svc) > 0 && svc[0] != nil {
		serviceImpl = svc[0]
	}

	return &Wrapper[M, REQ, RSP]{
		route:  route,
		public: public,
		svc:    serviceImpl,
	}
}
