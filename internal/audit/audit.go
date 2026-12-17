// Package audit writes append-only JSONL audit events and propagates request
// IDs through tool-call contexts.
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type requestIDContextKey struct{}
type actorContextKey struct{}

// WithRequestID attaches an audit correlation ID to a tool-call context.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, requestID)
}

// RequestIDFromContext returns the current correlation ID.
func RequestIDFromContext(ctx context.Context) string {
	requestID, _ := ctx.Value(requestIDContextKey{}).(string)
	return requestID
}

// WithActor attaches the non-reversible caller identity used for ownership
// checks such as change-plan confirmation.
func WithActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorContextKey{}, actor)
}

// ActorFromContext returns the caller identity attached to a tool call.
func ActorFromContext(ctx context.Context) string {
	actor, _ := ctx.Value(actorContextKey{}).(string)
	return actor
}

// Event is the stable JSONL audit record schema.
type Event struct {
	Timestamp  string   `json:"timestamp"`
	RequestID  string   `json:"request_id"`
	Actor      string   `json:"actor,omitempty"`
	Tool       string   `json:"tool"`
	Operation  string   `json:"operation"`
	Clusters   []string `json:"clusters,omitempty"`
	Namespace  string   `json:"namespace,omitempty"`
	Result     string   `json:"result"`
	Error      string   `json:"error,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// Writer appends audit events under a process-wide lock.
type Writer struct {
	file *os.File
	mu   sync.Mutex
}

// NewWriter opens or creates the audit log. Generated audit directories use
// restrictive permissions, but audit records are not a credential store.
func NewWriter(path string) (*Writer, error) {
	if path == "" {
		return nil, errors.New("audit path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create audit directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	return &Writer{file: file}, nil
}

// Write appends one event. The caller must treat an error as an operational
// failure rather than silently dropping the audit record.
func (w *Writer) Write(event Event) error {
	if w == nil {
		return errors.New("audit writer is not configured")
	}
	event.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return errors.New("audit writer is closed")
	}
	encoder := json.NewEncoder(w.file)
	if err := encoder.Encode(event); err != nil {
		return fmt.Errorf("encode audit event: %w", err)
	}
	return nil
}

// Close closes the audit log.
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// TokenIdentifier returns a non-reversible stable identifier suitable for audit
// records. It never exposes the source token.
func TokenIdentifier(token string) string {
	if token == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(digest[:8])
}
