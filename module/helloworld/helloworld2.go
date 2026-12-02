package helloworld

import (
	"github.com/hydroan/gst"         //gst:import the module is the example a project copies as it stands
	"github.com/hydroan/gst/model"   //gst:import the module is the example a project copies as it stands
	"github.com/hydroan/gst/service" //gst:import the module is the example a project copies as it stands
)

var _ gst.Module[*Helloworld2, *Helloworld2, *Helloworld2] = (*Module2)(nil)

type Helloworld2 struct {
	Before string `json:"before" query:"before"`
	After  string `json:"after" query:"after"`

	model.Base
}

// TableName pins the table name gorm would otherwise derive.
func (Helloworld2) TableName() string { return "helloworld2" }

type Service2 struct {
	service.Base[*Helloworld2, *Helloworld2, *Helloworld2]
}

type Module2 struct{}

func (*Module2) Service() gst.Service[*Helloworld2, *Helloworld2, *Helloworld2] {
	return &Service2{}
}

func (*Module2) Route() string {
	return "hello-world2"
}

// Param returns the route parameter identifier.
// returns empty string to use default "id".
func (*Module2) Param() string {
	return ""
}

func (*Module2) Public() bool {
	return false
}
