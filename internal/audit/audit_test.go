package audit

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriter_AppendsJSONLWithoutToken(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writer, err := NewWriter(path)
	if err != nil {
		t.Fatalf("NewWriter() error = %v", err)
	}
	ctx := WithRequestID(context.Background(), "req-1")
	if got := RequestIDFromContext(ctx); got != "req-1" {
		t.Fatalf("RequestIDFromContext() = %q", got)
	}
	if err := writer.Write(Event{
		RequestID: RequestIDFromContext(ctx),
		Actor:     TokenIdentifier("token-id:token-secret"),
		Tool:      "ops_namespace_search",
		Operation: "read",
		Clusters:  []string{"c-abc12"},
		Namespace: "aiart-release",
		Result:    "success",
	}); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		t.Fatal("expected one audit record")
	}
	var event Event
	if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
		t.Fatalf("decode audit event: %v", err)
	}
	if event.RequestID != "req-1" || event.Tool != "ops_namespace_search" {
		t.Fatalf("event = %#v", event)
	}
	if strings.Contains(scanner.Text(), "token-secret") {
		t.Fatal("audit record contains a secret")
	}
}

func TestTokenIdentifier_IsStableAndDoesNotExposeToken(t *testing.T) {
	t.Parallel()
	first := TokenIdentifier("token-id:token-secret")
	second := TokenIdentifier("token-id:token-secret")
	if first != second {
		t.Fatal("token identifier is not stable")
	}
	if strings.Contains(first, "token-secret") || !strings.HasPrefix(first, "sha256:") {
		t.Fatalf("unexpected token identifier %q", first)
	}
}
