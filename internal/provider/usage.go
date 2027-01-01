package provider

import (
	"encoding/json"

	"reviewloop/internal/contract"
)

// Usage is optional telemetry. Malformed or incomplete counters never turn a
// successful answer into a provider failure or a free call.
func recordUsage(u *contract.Usage, data json.RawMessage) {
	if u == nil {
		return
	}
	type details struct {
		Cached int64 `json:"cached_tokens"`
	}
	var v struct {
		Input         *int64  `json:"input_tokens"`
		Cached        int64   `json:"cached_input_tokens"`
		Output        *int64  `json:"output_tokens"`
		Prompt        *int64  `json:"prompt_tokens"`
		Completion    *int64  `json:"completion_tokens"`
		InputDetails  details `json:"input_tokens_details"`
		PromptDetails details `json:"prompt_tokens_details"`
	}
	if json.Unmarshal(data, &v) != nil {
		u.Missing++
		return
	}
	if v.Input == nil && v.Output == nil {
		v.Input, v.Output = v.Prompt, v.Completion
	}
	cached := max(v.Cached, v.InputDetails.Cached, v.PromptDetails.Cached)
	if v.Input == nil || v.Output == nil || *v.Input < cached || *v.Output < 0 || v.Cached < 0 || v.InputDetails.Cached < 0 || v.PromptDetails.Cached < 0 || *v.Input > 1<<40 || *v.Output > 1<<40 {
		u.Missing++
		return
	}
	u.Turns++
	u.Input += *v.Input
	u.Cached += cached
	u.Output += *v.Output
}
