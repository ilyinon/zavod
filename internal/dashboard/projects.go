package dashboard

import (
	"net/http"

	"reviewloop/internal/contract"
)

func (s *Server) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.Service.Store.Projects(r.Context())
		respond(w, data, err)
	})
	mux.HandleFunc("POST /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		var p contract.Project
		if !decode(w, r, &p) {
			return
		}
		data, err := s.Service.CreateProject(r.Context(), p)
		respond(w, data, err)
	})
	mux.HandleFunc("GET /api/v1/projects/{id}/snapshot", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.Service.Store.ProjectSnapshot(r.Context(), r.PathValue("id"))
		respond(w, data, err)
	})
	mux.HandleFunc("POST /api/v1/projects/{id}/tasks", func(w http.ResponseWriter, r *http.Request) {
		var task contract.TaskInput
		if !decode(w, r, &task) {
			return
		}
		data, err := s.Service.CreateTask(r.Context(), r.PathValue("id"), task)
		respond(w, data, err)
	})
	mux.HandleFunc("POST /api/v1/projects/{id}/tasks/{task}/start", func(w http.ResponseWriter, r *http.Request) {
		var opts contract.StartTask
		if !decode(w, r, &opts) {
			return
		}
		data, err := s.Service.StartTask(r.Context(), r.PathValue("id"), r.PathValue("task"), opts)
		respond(w, data, err)
	})
}
