package model

import (
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/hydroan/gst/internal/gst"
)

// registeredModels holds one value per model registered to keep a table, in
// registration order: the database runtime prepares their tables from it as
// the process starts (see CloseRegistration), and a schema dump or a migration
// plan reads it afterwards (see RegisteredModels). registrationClosed is set
// once the tables are prepared from it: a model registering after that would
// keep a table nothing prepares.
var (
	registeredMu       sync.Mutex
	registeredModels   []gst.Model
	registrationClosed bool
)

// Register records M as a registered model, for the database runtime to
// prepare its table as the process starts. Models that embed Empty are
// ignored: they map to no table. A model embedding a base type through a
// pointer — *Base, *AutoBase or *Empty — panics, telling the author to embed
// it by value: the framework recognizes the base types embedded by value only,
// and gg gen rejects the pointer form as well (see dsl.Validate).
//
// A package init function calls it, the generated one for the models of a
// project. Once the registration is closed (see CloseRegistration) a model
// keeping a table panics: its table is one nothing would prepare.
func Register[M gst.Model]() {
	typ := reflect.TypeFor[M]()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Struct {
		for field := range typ.Fields() {
			if !field.Anonymous || field.Type.Kind() != reflect.Pointer {
				continue
			}
			switch base := field.Type.Elem(); base {
			case reflect.TypeFor[Base](), reflect.TypeFor[AutoBase](), reflect.TypeFor[Empty]():
				panic(fmt.Sprintf("model %s embeds *model.%s; embed model.%[2]s by value: the framework recognizes model.%[2]s only when it is embedded by value", typ, base.Name()))
			}
		}
	}

	if !IsTableModel[M]() {
		return
	}
	registeredMu.Lock()
	defer registeredMu.Unlock()
	if registrationClosed {
		panic(fmt.Sprintf("model: Register[%s] after the tables of the registered models were prepared; register models in package init functions", reflect.TypeFor[M]()))
	}
	registeredModels = append(registeredModels, newModel[M]())
}

// CloseRegistration closes the registration of models and returns the ones
// registered, in registration order, for the database runtime to prepare
// their tables. The start of the process calls it once every package has
// initialized.
func CloseRegistration() []gst.Model {
	registeredMu.Lock()
	defer registeredMu.Unlock()
	registrationClosed = true
	return slices.Clone(registeredModels)
}

// RegisteredModels returns independent values of the models registered
// through Register. Mutating them does not change what is registered.
func RegisteredModels() []any {
	registeredMu.Lock()
	defer registeredMu.Unlock()

	models := make([]any, 0, len(registeredModels))
	for _, m := range registeredModels {
		models = append(models, newModelOf(m))
	}
	return models
}

// newModel returns a fresh zero value of M.
func newModel[M gst.Model]() M {
	return reflect.New(reflect.TypeOf(*new(M)).Elem()).Interface().(M) //nolint:errcheck
}

// newModelOf returns a fresh zero value of m's concrete type.
func newModelOf(m gst.Model) gst.Model {
	typ := reflect.TypeOf(m)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return reflect.New(typ).Interface().(gst.Model) //nolint:errcheck
}
