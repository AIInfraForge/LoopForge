//go:build !linux && !darwin && !windows

package feishubox

import "context"

func nativeRun(context.Context, string, []byte) ([]byte, error) { return nil, errMode }
