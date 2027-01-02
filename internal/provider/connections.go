package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
)

func codexEnv() []string {
	env := process.Env(nil)
	if value := os.Getenv("CODEX_HOME"); value != "" {
		env = append(env, "CODEX_HOME="+value)
	}
	return env
}

// Login status is local. Never return CLI output (it can include part of a key).
func CheckChatGPT(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "login", "status")
	cmd.Env = codexEnv()
	out, err := cmd.CombinedOutput()
	if cmd.Err != nil {
		return contract.Fail("provider_unavailable", "Установи Codex CLI на компьютере контроллера и выполни codex login.")
	}
	if err != nil || !strings.Contains(strings.ToLower(string(out)), "logged in using chatgpt") {
		return contract.Fail("provider_unavailable", "Вход через ChatGPT не подтверждён. Выполни codex login под пользователем контроллера и выбери ChatGPT.")
	}
	return nil
}

// LocalModels only reads the catalog. It never sends a prompt or follows redirects.
func LocalModels(ctx context.Context, m contract.SavedModel) ([]string, error) {
	m.Model = "discovery"
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if m.Kind != "local" {
		return nil, contract.Fail("invalid_input", "Нужен локальный сервер.")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(m.BaseURL, "/")+"/models", nil)
	if err != nil {
		return nil, contract.Fail("invalid_input", "Проверь адрес сервера.")
	}
	if m.UseKey {
		token := os.Getenv("ZAVOD_LOCAL_API_KEY")
		if token == "" {
			return nil, contract.Fail("invalid_input", "У контроллера не задан ZAVOD_LOCAL_API_KEY.")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := New().HTTP.Do(req)
	if err != nil {
		return nil, contract.Fail("provider_unavailable", "Нет ответа от сервера. Проверь URL и доступ с компьютера контроллера.")
	}
	defer resp.Body.Close()
	var catalog struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&catalog) != nil {
		return nil, contract.Fail("provider_unavailable", "Не удалось прочитать /models. Проверь URL и авторизацию или введи ID вручную.")
	}
	var ids []string
	for _, item := range catalog.Data {
		m.Model = item.ID
		if m.Validate() == nil {
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil, contract.Fail("provider_unavailable", "Список моделей пуст. Загрузи модель на сервере.")
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
