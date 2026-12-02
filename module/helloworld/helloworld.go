package helloworld

import (
	"github.com/hydroan/gst"         //gst:import the module is the example a project copies as it stands
	"github.com/hydroan/gst/model"   //gst:import the module is the example a project copies as it stands
	"github.com/hydroan/gst/service" //gst:import the module is the example a project copies as it stands
)

var _ gst.Module[*Helloworld, *Req, *Rsp] = (*Module)(nil)

// Helloworld is the model definition.
type Helloworld struct {
	model.Empty
}

// Req is the custom request type.
type Req struct {
	Field1 string `json:"field1"`
	Field2 int    `json:"field2"`
}

// Rsp is the custom response type.
type Rsp struct {
	Field3 string `json:"field3"`
	Field4 int    `json:"field4"`
}

// Service implements the `gst.Service` interface.
type Service struct {
	service.Base[*Helloworld, *Req, *Rsp]
}

// Module implements the `gst.Module` interface.
type Module struct{}

func (Module) Service() gst.Service[*Helloworld, *Req, *Rsp] {
	return &Service{}
}
func (Module) Public() bool  { return false }
func (Module) Route() string { return "hello-world" }
func (Module) Param() string { return "id" }
