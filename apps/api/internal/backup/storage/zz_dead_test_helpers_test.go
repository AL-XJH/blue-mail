package storage

import (
	"context"
	"io"
	"net"
	"net/url"
)

// Test-only helpers kept out of the production binary.

func DecodeConfig(r io.Reader) (Config, error) {
	return DecodeConfigWithNetworkPolicy(r, nil)
}

func endpointURL(value string) (*url.URL, error) {
	return endpointURLWithPolicy(value, nil)
}

func publicDial(ctx context.Context, network, address string, lookup lookupIP, dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	return policyDial(ctx, network, address, nil, lookup, dial)
}
