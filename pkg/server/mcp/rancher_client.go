package mcp

import (
	"fmt"

	"github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/core/config"
)

func newRancherAPIClient(cfg *config.StaticConfig) (*rancher.Client, error) {
	if cfg == nil {
		return nil, fmt.Errorf("rancher configuration is required")
	}
	return rancher.New(rancher.Config{
		BaseURL:            cfg.RancherServerURL,
		Token:              cfg.RancherToken,
		AccessKey:          cfg.RancherAccessKey,
		SecretKey:          cfg.RancherSecretKey,
		CAFile:             cfg.RancherCAFile,
		InsecureSkipVerify: cfg.RancherTLSInsecure,
		RequestTimeout:     cfg.RancherRequestTimeout,
		ClusterCacheTTL:    cfg.MultiCluster.ClusterCacheTTL,
	})
}

func newRancherAPIClientWithToken(cfg *config.StaticConfig, token string) (*rancher.Client, error) {
	if cfg == nil {
		return nil, fmt.Errorf("rancher configuration is required")
	}
	return rancher.New(rancher.Config{
		BaseURL:            cfg.RancherServerURL,
		Token:              token,
		CAFile:             cfg.RancherCAFile,
		InsecureSkipVerify: cfg.RancherTLSInsecure,
		RequestTimeout:     cfg.RancherRequestTimeout,
		ClusterCacheTTL:    cfg.MultiCluster.ClusterCacheTTL,
	})
}
