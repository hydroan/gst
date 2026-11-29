package model_test

import (
	"slices"
	"testing"

	"github.com/hydroan/gst/internal/model"
	"github.com/stretchr/testify/require"
)

// RegisteredSample is a database-backed model, so registering it records it.
type RegisteredSample struct {
	Name string

	model.Base
}

func (*RegisteredSample) TableName() string { return "registered_samples" }

// SkippedSample embeds Empty, so it maps to no table and registering it does
// nothing.
type SkippedSample struct {
	model.Empty
}

// PointerEmptySample, PointerBaseSample and PointerAutoBaseSample embed a base
// type through a pointer, the form Register rejects.
type PointerEmptySample struct {
	Name string

	*model.Empty
}

type PointerBaseSample struct {
	Name string

	*model.Base
}

func (*PointerBaseSample) TableName() string { return "pointer_base_samples" }

type PointerAutoBaseSample struct {
	Name string

	*model.AutoBase
}

func (*PointerAutoBaseSample) TableName() string { return "pointer_auto_base_samples" }

func TestRegister(t *testing.T) {
	registered := func() bool {
		return slices.ContainsFunc(model.RegisteredModels(), func(m any) bool {
			_, ok := m.(*RegisteredSample)
			return ok
		})
	}

	t.Run("a database backed model is recorded", func(t *testing.T) {
		require.False(t, registered(), "the sample must not be registered before the subtest registers it")

		model.Register[*RegisteredSample]()

		// The recorded set is what the database runtime prepares tables from
		// and what a schema dump reads.
		require.True(t, registered())
	})

	t.Run("an empty model maps to no table", func(t *testing.T) {
		before := len(model.RegisteredModels())

		model.Register[*SkippedSample]()

		require.Len(t, model.RegisteredModels(), before)
	})

	t.Run("a base type embedded by pointer is rejected", func(t *testing.T) {
		before := len(model.RegisteredModels())

		require.PanicsWithValue(t, "model model_test.PointerEmptySample embeds *model.Empty; embed model.Empty by value: the framework recognizes model.Empty only when it is embedded by value", func() {
			model.Register[*PointerEmptySample]()
		})
		require.PanicsWithValue(t, "model model_test.PointerBaseSample embeds *model.Base; embed model.Base by value: the framework recognizes model.Base only when it is embedded by value", func() {
			model.Register[*PointerBaseSample]()
		})
		require.PanicsWithValue(t, "model model_test.PointerAutoBaseSample embeds *model.AutoBase; embed model.AutoBase by value: the framework recognizes model.AutoBase only when it is embedded by value", func() {
			model.Register[*PointerAutoBaseSample]()
		})
		require.Len(t, model.RegisteredModels(), before)
	})

	t.Run("recorded models are handed out independently", func(t *testing.T) {
		require.True(t, registered(), "the first subtest registers the sample this one reads back")

		sample := func() *RegisteredSample {
			for _, m := range model.RegisteredModels() {
				if s, ok := m.(*RegisteredSample); ok {
					return s
				}
			}
			t.Fatal("the registered sample went missing")
			return nil
		}

		sample().Name = "mutated"

		require.Empty(t, sample().Name, "mutating a handed-out model must not change what is registered")
	})
}
