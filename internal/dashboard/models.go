package dashboard

import (
	"net/http"
	"os"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/provider"
)

func (s *Server) modelRoutes(mux *http.ServeMux) {
	list := func(w http.ResponseWriter, r *http.Request) {
		entries, err := s.Service.Store.Models(r.Context())
		respond(w, entries, err)
	}
	mux.HandleFunc("GET /api/v1/settings/models", list)
	mux.HandleFunc("POST /api/v1/settings/models/discover", func(w http.ResponseWriter, r *http.Request) {
		var input contract.SavedModel
		if !decode(w, r, &input) {
			return
		}
		ids, err := provider.LocalModels(r.Context(), input)
		respond(w, ids, err)
	})
	mux.HandleFunc("POST /api/v1/settings/models", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Remove   string               `json:"remove,omitempty"`
			Activate *contract.SavedModel `json:"activate,omitempty"`
		}
		if !decode(w, r, &input) {
			return
		}
		ctx := r.Context()
		var err error
		switch {
		case input.Remove != "" && input.Activate == nil:
			err = s.Service.Store.RemoveModel(ctx, input.Remove)
		case input.Remove == "" && input.Activate != nil:
			m := *input.Activate
			m.BaseURL = strings.TrimRight(strings.TrimSpace(m.BaseURL), "/")
			m.Model = strings.TrimSpace(m.Model)
			err = m.Validate()
			if err == nil && m.Kind == "chatgpt" {
				err = provider.CheckChatGPT(ctx)
			}
			if err == nil && m.UseKey && os.Getenv("ZAVOD_LOCAL_API_KEY") == "" {
				err = contract.Fail("invalid_input", "У контроллера не задан ZAVOD_LOCAL_API_KEY.")
			}
			if err == nil {
				err = s.Service.Store.ActivateModel(ctx, m)
			}
		default:
			err = contract.Fail("invalid_input", "Выбери модель или подключение для удаления.")
		}
		if err != nil {
			respond(w, nil, err)
			return
		}
		list(w, r)
	})
}
