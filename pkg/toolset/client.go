// Package toolset defines the framework for MCP tool registration, including
// combined client access, annotations, and tool grouping.
package toolset

import (
	"context"
	"fmt"

	"github.com/futuretea/rancher-mcp-server/pkg/client/norman"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset/paramutil"
)

// CombinedClient holds both Norman and Steve clients.
type CombinedClient struct {
	Norman     *norman.Client
	Steve      *steve.Client
	Rancher    *rancherapi.Client
	closeable  bool
	normanErr  error
	rancherErr error
}

// NewCombinedClient creates a CombinedClient. When closeable is false, Close is a no-op.
func NewCombinedClient(normanClient *norman.Client, steveClient *steve.Client, closeable bool) *CombinedClient {
	return &CombinedClient{
		Norman:    normanClient,
		Steve:     steveClient,
		closeable: closeable,
	}
}

// Close releases request-scoped resources when the client is closeable.
// For static clients it is a no-op so shared connection pools are not closed.
func (c *CombinedClient) Close() {
	if c == nil || !c.closeable {
		return
	}
	if c.Norman != nil {
		c.Norman.Close()
	}
	if c.Steve != nil {
		c.Steve.Close()
	}
	if c.Rancher != nil {
		c.Rancher.CloseIdleConnections()
	}
}

// IsCloseable reports whether Close() will release request-scoped resources.
func (c *CombinedClient) IsCloseable() bool {
	return c != nil && c.closeable
}

// ClientResolver resolves a CombinedClient for the current request.
type ClientResolver interface {
	Resolve(ctx context.Context) (*CombinedClient, error)
}

// SetNormanError records why the Norman client could not be initialized, so
// ValidateNormanClient can report the underlying cause instead of only the
// generic "not configured" hint.
func (c *CombinedClient) SetNormanError(err error) {
	if c != nil {
		c.normanErr = err
	}
}

// SetRancherError records why the Rancher ops client could not be initialized.
func (c *CombinedClient) SetRancherError(err error) {
	if c != nil {
		c.rancherErr = err
	}
}

// RancherInitCause reports the recorded Rancher ops client initialization
// failure, or nil when no cause is known.
func (c *CombinedClient) RancherInitCause() error {
	if c == nil {
		return nil
	}
	return c.rancherErr
}

// NormanInitCause reports the recorded Norman initialization failure, or nil
// when no cause is known.
func NormanInitCause(client interface{}) error {
	if combined, ok := client.(*CombinedClient); ok && combined != nil {
		return combined.normanErr
	}
	return nil
}

// normanUnavailableError reports the missing Norman client, including the
// construction failure that caused it when one is known.
func (c *CombinedClient) normanUnavailableError() error {
	if c != nil && c.normanErr != nil {
		return fmt.Errorf("%w: %v", paramutil.ErrRancherNotConfigured, c.normanErr)
	}
	return paramutil.ErrRancherNotConfigured
}

// ValidateNormanClient validates and returns a configured Norman client.
// Returns ErrRancherNotConfigured if the client is nil or not configured.
func ValidateNormanClient(client interface{}) (*norman.Client, error) {
	// Check if it's a CombinedClient first
	if combined, ok := client.(*CombinedClient); ok {
		if combined.Norman == nil || !combined.Norman.IsUsable() {
			return nil, combined.normanUnavailableError()
		}
		return combined.Norman, nil
	}

	// Legacy: direct Norman client
	normanClient, ok := client.(*norman.Client)
	if !ok || normanClient == nil || !normanClient.IsUsable() {
		return nil, paramutil.ErrRancherNotConfigured
	}
	return normanClient, nil
}

// ValidateSteveClient validates and returns a configured Steve client.
// Returns ErrSteveNotConfigured if the client is nil.
func ValidateSteveClient(client interface{}) (*steve.Client, error) {
	// Check if it's a CombinedClient first
	if combined, ok := client.(*CombinedClient); ok {
		if combined.Steve == nil {
			return nil, paramutil.ErrSteveNotConfigured
		}
		return combined.Steve, nil
	}

	// Direct Steve client
	steveClient, ok := client.(*steve.Client)
	if !ok || steveClient == nil {
		return nil, paramutil.ErrSteveNotConfigured
	}
	return steveClient, nil
}

// ValidateRancherClient validates and returns the Rancher ops client.
func ValidateRancherClient(client interface{}) (*rancherapi.Client, error) {
	combined, ok := client.(*CombinedClient)
	if !ok || combined == nil || combined.Rancher == nil {
		if ok && combined != nil && combined.RancherInitCause() != nil {
			return nil, fmt.Errorf("%w: %v", paramutil.ErrRancherOpsNotConfigured, combined.RancherInitCause())
		}
		return nil, paramutil.ErrRancherOpsNotConfigured
	}
	return combined.Rancher, nil
}
