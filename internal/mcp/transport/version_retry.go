package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// Once the peer has answered as modern, a failed second probe must never be
// interpreted as evidence to start a legacy handshake.
var errModernDiscoveryRetry = errors.New("modern discovery retry failed")

func modernRetryVersion(err error, requested string) string {
	if requested == "" {
		return ""
	}
	var rpc *mcp.Error
	var te *Error
	if !errors.As(err, &rpc) && errors.As(err, &te) && te.StatusCode == 400 {
		rpc = te.rpcError
	}
	if rpc == nil || rpc.Code != mcp.CodeUnsupportedProtocolVersion {
		return ""
	}
	var data mcp.UnsupportedVersionData
	if json.Unmarshal(rpc.Data, &data) != nil || data.Requested != requested {
		return ""
	}
	// A modern error is evidence that this connection speaks the modern
	// binding. Even a listed legacy version would require a different era.
	if slices.Contains(data.Supported, mcp.Version2026) {
		return mcp.Version2026
	}
	return ""
}

// callWithVersionRetry replays at most one RPC explicitly rejected before
// dispatch for its version. Each call closure allocates a new JSON-RPC ID.
func callWithVersionRetry(ctx context.Context, method string, params json.RawMessage, call func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	res, err := call(params)
	if err == nil || ctx.Err() != nil {
		return res, err
	}
	requested := versionForHeader(params)
	version := modernRetryVersion(err, requested)
	if version == "" {
		return res, err
	}
	if version != requested {
		var top, meta map[string]json.RawMessage
		if json.Unmarshal(params, &top) != nil || json.Unmarshal(top["_meta"], &meta) != nil {
			return res, err
		}
		meta["io.modelcontextprotocol/protocolVersion"], _ = json.Marshal(version)
		top["_meta"], _ = json.Marshal(meta)
		params, _ = json.Marshal(top)
	}
	res, retryErr := call(params)
	return res, versionRetryError(method, retryErr)
}

func versionRetryError(method string, err error) error {
	if err != nil && method == mcp.MethodDiscover {
		return fmt.Errorf("%w: %w", errModernDiscoveryRetry, err)
	}
	return err
}

func marshalRequestParams(params any, meta *mcp.RequestMeta) (json.RawMessage, error) {
	raw, err := marshalParams(params)
	if err == nil {
		raw, err = injectMeta(raw, meta)
	}
	if err != nil {
		return nil, &Error{Class: ClassFatal, Err: err}
	}
	return raw, nil
}
