package column

import (
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
)

type empty struct {
	model.Empty
}

type rsp = map[string][]string

type srv struct {
	service.Base[*empty, *empty, rsp]
}
