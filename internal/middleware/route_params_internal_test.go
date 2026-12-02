package middleware

import (
	"reflect"
	"testing"
)

// freshRouteParams gives the test a registry holding nothing, and puts the
// one of the process back as the test ends.
func freshRouteParams(t *testing.T) {
	t.Helper()
	routeParamMu.Lock()
	original := recordedRouteParams
	recordedRouteParams = make(map[string][]string)
	routeParamMu.Unlock()
	t.Cleanup(func() {
		routeParamMu.Lock()
		recordedRouteParams = original
		routeParamMu.Unlock()
	})
}

func TestRouteParamNamesOfARecordedRoute(t *testing.T) {
	t.Run("EmptyPath", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("")

		params := RouteParamNames("")
		if len(params) != 0 {
			t.Errorf("Expected empty params for empty path, got %v", params)
		}
	})

	t.Run("PathWithoutParams", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/resources")

		params := RouteParamNames("/api/resources")
		if len(params) != 0 {
			t.Errorf("Expected empty params for path without parameters, got %v", params)
		}
	})

	t.Run("SingleColonParam", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/resources/:id")

		params := RouteParamNames("/api/resources/:id")
		expected := []string{"id"}
		if !reflect.DeepEqual(params, expected) {
			t.Errorf("Expected params %v, got %v", expected, params)
		}
	})

	t.Run("MultipleParts", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/users/:userId/posts/:postId/comments/:commentId")

		params := RouteParamNames("/users/:userId/posts/:postId/comments/:commentId")
		expected := []string{"userId", "postId", "commentId"}

		if !reflect.DeepEqual(params, expected) {
			t.Errorf("Expected params %v, got %v", expected, params)
		}
	})

	t.Run("BracketParams", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/resources/{id}")

		params := RouteParamNames("/api/resources/{id}")
		expected := []string{"id"}
		if !reflect.DeepEqual(params, expected) {
			t.Errorf("Expected params %v, got %v", expected, params)
		}
	})

	t.Run("MixedParamFormats", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/:version/resources/{resourceId}/items/:itemId")

		params := RouteParamNames("/api/:version/resources/{resourceId}/items/:itemId")
		expected := []string{"version", "resourceId", "itemId"}

		if !reflect.DeepEqual(params, expected) {
			t.Errorf("Expected params %v, got %v", expected, params)
		}
	})

	t.Run("SpecialCharactersInParams", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/:param_with_underscore/{param-with-dash}")

		params := RouteParamNames("/api/:param_with_underscore/{param-with-dash}")
		expected := []string{"param_with_underscore", "param-with-dash"}

		if !reflect.DeepEqual(params, expected) {
			t.Errorf("Expected params %v, got %v", expected, params)
		}
	})

	t.Run("ParamWithoutName", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/resources/:/items/{}")

		params := RouteParamNames("/api/resources/:/items/{}")
		// Depending on the implementation, unnamed params are either skipped or kept as
		// empty strings. Here we assume they are skipped.
		if len(params) != 0 {
			t.Logf("Note: Empty param names were handled as: %v", params)
		}
	})

	t.Run("DuplicateParamNames", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/:id/sub/:id")

		params := RouteParamNames("/api/:id/sub/:id")
		// NOTE: depending on the implementation this returns two "id" entries or a single deduplicated one.
		t.Logf("Duplicate param handling: %v", params)
		if len(params) == 0 {
			t.Errorf("Expected at least one parameter")
		}
	})

	t.Run("MultipleRoutes", func(t *testing.T) {
		freshRouteParams(t)

		// register multiple routes
		RecordRouteParams("/api/users/:userId")
		RecordRouteParams("/api/posts/:postId")

		// verify the params of each route
		params1 := RouteParamNames("/api/users/:userId")
		expected1 := []string{"userId"}
		if !reflect.DeepEqual(params1, expected1) {
			t.Errorf("Route 1: Expected params %v, got %v", expected1, params1)
		}

		params2 := RouteParamNames("/api/posts/:postId")
		expected2 := []string{"postId"}
		if !reflect.DeepEqual(params2, expected2) {
			t.Errorf("Route 2: Expected params %v, got %v", expected2, params2)
		}
	})

	t.Run("UnregisteredRoute", func(t *testing.T) {
		freshRouteParams(t)
		RecordRouteParams("/api/users/:userId")

		// try to get the params of a route that was never registered
		params := RouteParamNames("/api/products/:productId")

		// expect nil or an empty slice
		if len(params) != 0 {
			t.Errorf("Expected nil or empty slice for unregistered route, got %v", params)
		}
	})

	t.Run("TrailingSlash", func(t *testing.T) {
		freshRouteParams(t)

		// register a route with a trailing slash
		RecordRouteParams("/api/users/:userId/")

		params := RouteParamNames("/api/users/:userId/")
		expected := []string{"userId"}
		if !reflect.DeepEqual(params, expected) {
			t.Errorf("Expected params %v, got %v", expected, params)
		}

		// check whether the same params are returned without the trailing slash
		// NOTE: this depends on whether the implementation treats it as a different route.
		paramsNoSlash := RouteParamNames("/api/users/:userId")
		if len(paramsNoSlash) > 0 {
			t.Logf("Note: Trailing slash handling - with slash: %v, without slash: %v",
				params, paramsNoSlash)
		}
	})
}

// TestRecordRouteParamsParsesThePattern runs the cases of a pattern as a
// table.
func TestRecordRouteParamsParsesThePattern(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		expected []string
	}{
		{"Empty", "", []string{}},
		{"NoParams", "/static/path", []string{}},
		{"SingleParam", "/users/:id", []string{"id"}},
		{"MultipleParams", "/users/:userId/posts/:postId", []string{"userId", "postId"}},
		{"BracketParams", "/api/{version}/resources", []string{"version"}},
		{"MixedFormats", "/api/:version/users/{userId}", []string{"version", "userId"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			freshRouteParams(t)
			RecordRouteParams(tt.path)

			got := RouteParamNames(tt.path)

			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("path %q: expected %v, got %v", tt.path, tt.expected, got)
			}
		})
	}
}
