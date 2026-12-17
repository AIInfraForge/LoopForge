package domain

import "encoding/json"

const RunnerFeishuHeader = "X-LoopForge-Feishu-CLI"

// RunnerFeishuRequest is only valid on a pinned, authenticated control socket.
// A check carries no CLI input. A run carries only a single-use opaque grant.
type RunnerFeishuRequest struct {
	Session string          `json:"session"`
	Nonce   string          `json:"nonce"`
	Expires int64           `json:"expires"`
	Mode    string          `json:"mode"`
	Check   bool            `json:"check,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
}

func ValidFeishuMode(mode string) bool { return mode == "docker" || mode == "native" }

type RunnerFeishuCheck struct {
	Version string `json:"version"`
	Ready   bool   `json:"ready"`
	Reason  string `json:"reason,omitempty"`
}
