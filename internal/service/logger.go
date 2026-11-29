package service

import (
	"reflect"
	"strings"

	"github.com/hydroan/gst/internal/logger"
)

// Init hands every registered service the service logger and closes the
// registry: the services all registered from package init functions, before
// the logger existed, and one registering from now on panics (see
// RegisterInstance). Bootstrap runs it once the loggers exist; a second call
// does nothing.
func Init() error {
	mu.Lock()
	defer mu.Unlock()
	if initialized {
		return nil
	}
	for _, svc := range services {
		setLogger(svc)
	}
	initialized = true
	return nil
}

func setLogger(s any) {
	// Check logger.Service is nil to avoid panic "panic: reflect: call of
	// reflect.Value.Set on zero Value" in statement
	// "fieldLogger.Set(reflect.ValueOf(logger.Service))".
	if logger.Service == nil {
		return
	}
	typ := reflect.TypeOf(s)
	val := reflect.ValueOf(s)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	for val.Kind() == reflect.Pointer {
		val = val.Elem()
	}
	for i := range typ.NumField() {
		switch strings.ToLower(typ.Field(i).Name) {
		case "logger": // the service declares a Logger field of its own
			if val.Field(i).IsZero() {
				val.Field(i).Set(reflect.ValueOf(logger.Service))
			}
		case "base": // the service takes its Logger from the Base it embeds
			fieldLogger := val.Field(i).FieldByName("Logger")
			if fieldLogger.IsZero() {
				fieldLogger.Set(reflect.ValueOf(logger.Service))
			}
		}
	}
}
