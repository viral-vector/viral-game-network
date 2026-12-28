package main

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"
	"viral-game-network/tests/support"

	"github.com/gofiber/fiber/v3"
)

func TestPublicRoutesAndAuthenticationBoundary(t *testing.T) {
	server := support.Redis(t)
	t.Setenv("CACHE_ENDPOINT", server.Addr())
	app := NewApp("../views", "../public")
	defer app.Shutdown()
	for _, tc := range []struct {
		path   string
		status int
	}{{"/", 200}, {"/health", 200}, {"/ready", 503}, {"/api/lobby", 401}, {"/admin", 302}, {"/missing", 404}} {
		t.Run(tc.path, func(t *testing.T) {
			response, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.status {
				body, _ := io.ReadAll(response.Body)
				t.Fatalf("status %d: %s", response.StatusCode, body)
			}
			if tc.path == "/health" {
				var body map[string]string
				json.NewDecoder(response.Body).Decode(&body)
				if body["status"] != "success" {
					t.Fatal(body)
				}
			}
		})
	}
}

func TestClientAddressBehindProxy(t *testing.T) {
	server := support.Redis(t)
	t.Setenv("CACHE_ENDPOINT", server.Addr())
	// app.Test's requests come from 0.0.0.0.
	for _, tc := range []struct{ name, proxies, want string }{
		{"no proxy listed: the header is not believed", "", "0.0.0.0"},
		{"another proxy listed", "10.0.0.0/8", "0.0.0.0"},
		{"behind the listed proxies: the client's, not one it made up", "0.0.0.0, 10.0.0.0/8", "203.0.113.7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VNET_TRUSTED_PROXIES", tc.proxies)
			app := NewApp("../views", "../public")
			defer app.Shutdown()
			app.Get("/inspect-ip", func(c fiber.Ctx) error { return c.SendString(c.IP()) })
			request := httptest.NewRequest("GET", "/inspect-ip", nil)
			request.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.7, 10.1.2.3")
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if body, _ := io.ReadAll(response.Body); string(body) != tc.want {
				t.Fatalf("address %q, want %q", body, tc.want)
			}
		})
	}
}

func TestRouteMetadataPreservesSearchAndPagingQuery(t *testing.T) {
	server := support.Redis(t)
	t.Setenv("CACHE_ENDPOINT", server.Addr())
	app := NewApp("../views", "../public")
	defer app.Shutdown()
	app.Get("/inspect-route", func(c fiber.Ctx) error { return c.JSON(c.Locals("route")) })
	path := "/inspect-route?search=some%20game&page=2&pageToken=cursor%2Bvalue"
	for _, target := range []string{path, "http://example.com" + path} {
		response, err := app.Test(httptest.NewRequest("GET", target, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var route map[string]string
		if err := json.NewDecoder(response.Body).Decode(&route); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 200 || route["path"] != "/inspect-route" || route["http"] != "http://example.com"+path {
			t.Fatalf("target=%s status=%d route=%v", target, response.StatusCode, route)
		}
	}
}

func TestBootstrapReturnsStorageFailure(t *testing.T) {
	support.Redis(t)
	if err := bootstrap(map[string]string{}); err == nil {
		t.Fatal("bootstrap accepted missing storage")
	}
}
