package aria2

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientPreservesJSONRPCErrorBodyOnHTTP400(t *testing.T) {
	const gid = "1234567890abcdef"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"error": map[string]any{
				"code":    1,
				"message": "GID#" + gid + " is not found",
			},
		})
	}))
	defer server.Close()

	client := New(server.URL, "")
	_, err := client.TellStatus(context.Background(), gid)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("expected structured JSON-RPC error, got %v", err)
	}
	if rpcErr.Code != 1 || rpcErr.Message != "GID#"+gid+" is not found" {
		t.Fatalf("JSON-RPC error body was not preserved: %#v", rpcErr)
	}
	if rpcErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 metadata, got %d", rpcErr.HTTPStatus)
	}
}

func TestClientPreservesAuthenticationRPCErrorOnHTTP401(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"error": map[string]any{
				"code":    1,
				"message": "Unauthorized",
			},
		})
	}))
	defer server.Close()

	client := New(server.URL, "")
	_, err := client.TellStatus(context.Background(), "1234567890abcdef")
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("expected structured authentication error, got %v", err)
	}
	if rpcErr.HTTPStatus != http.StatusUnauthorized || rpcErr.Message != "Unauthorized" {
		t.Fatalf("authentication error metadata was lost: %#v", rpcErr)
	}
}

func TestClientKeepsGenericHTTP400WhenBodyIsNotJSONRPC(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("bad request"))
	}))
	defer server.Close()

	client := New(server.URL, "")
	_, err := client.TellStatus(context.Background(), "1234567890abcdef")
	if err == nil || !strings.Contains(err.Error(), "400 Bad Request") {
		t.Fatalf("expected generic HTTP status error, got %v", err)
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		t.Fatalf("non-JSON-RPC HTTP error was misclassified: %#v", rpcErr)
	}
}
