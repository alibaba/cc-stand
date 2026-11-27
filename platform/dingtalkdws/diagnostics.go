package dingtalkdws

import (
	"context"
	"encoding/json"
	"fmt"
)

func AuthStatus(ctx context.Context, bin string) (bool, error) {
	out, err := RunCommand(ctx, bin, "auth", "status", "--format", "json")
	if err != nil {
		return false, err
	}
	return AuthStatusOK(out), nil
}
func Version(ctx context.Context, bin string) (map[string]any, error) {
	out, err := RunCommand(ctx, bin, "version", "--format", "json")
	if err != nil {
		return nil, err
	}
	var version map[string]any
	if json.Unmarshal(out, &version) != nil {
		return nil, fmt.Errorf("invalid DWS version response")
	}
	return version, nil
}
func RefreshCache(ctx context.Context, bin string) error {
	_, err := RunCommand(ctx, bin, "cache", "refresh")
	return err
}
