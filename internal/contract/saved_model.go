package contract

import (
	"net/url"
	"strings"
)

// SavedModel stores routing only. Credentials stay with Codex or the controller.
type SavedModel struct {
	Kind    string `json:"kind"`
	Model   string `json:"model"`
	BaseURL string `json:"base_url,omitempty"`
	UseKey  bool   `json:"use_key,omitempty"`
}

func (m SavedModel) Validate() error {
	if len(m.Model) > 256 || strings.TrimSpace(m.Model) == "" || strings.HasPrefix(m.Model, "-") || strings.ContainsAny(m.Model, "\r\n\x00") {
		return Fail("invalid_input", "Укажи ID модели.")
	}
	switch m.Kind {
	case "chatgpt":
		if m.BaseURL != "" || m.UseKey {
			return Fail("invalid_input", "Для ChatGPT используется только вход через Codex CLI.")
		}
	case "local":
		u, err := url.Parse(m.BaseURL)
		if err != nil || URL(m.BaseURL) != nil || u.Hostname() == "" || u.ForceQuery || len(m.BaseURL) > 1024 {
			return Fail("invalid_input", "Укажи базовый HTTP(S) URL без ключей, параметров и логина.")
		}
	default:
		return Fail("invalid_input", "Неизвестный тип подключения.")
	}
	return nil
}

// Bind replaces all model routes together. Never carry a cloud fallback or
// another model's price into a local run.
func (m SavedModel) Bind(p *Profile) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if p.Limits.CostUSD > 0 {
		return Fail("invalid_input", "Для денежного лимита нужны тарифы модели. Выбери модели из профиля.")
	}
	c := Connection{Provider: "codex", Binary: "codex", ChatGPTOnly: true, MaxConcurrency: 2}
	if m.Kind == "local" {
		c = Connection{Provider: "openai", API: "chat_completions", OutputFormat: "json_object", BaseURL: m.BaseURL, MaxConcurrency: 1}
		if m.UseKey {
			c.AuthEnv = "ZAVOD_LOCAL_API_KEY"
		}
	}
	p.Connections = map[string]Connection{"selected": c}
	p.Fallbacks = nil
	p.Models = map[string]Model{}
	for _, role := range append([]string{"test_generator"}, Roles...) {
		p.Models[role] = Model{Connection: "selected", Model: m.Model}
	}
	return nil
}
