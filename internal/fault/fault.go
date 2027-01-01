// Package fault provides per-instance failpoints for deterministic recovery tests.
// Hooks are never configured from profiles, environment variables or API inputs.
package fault

import "net/http"

type Edge string

const (
	Before Edge = "before"
	After  Edge = "after"
)

// Hook must be concurrency safe. An After error simulates a lost response.
type Hook func(point string, edge Edge) error

func (h Hook) Do(point string, write func() error) error {
	if h == nil {
		return write()
	}
	if err := h(point, Before); err != nil {
		return err
	}
	err := write()
	if lost := h(point, After); lost != nil {
		return lost
	}
	return err
}

func (h Hook) HTTP(point string, client *http.Client, req *http.Request) (*http.Response, error) {
	if h == nil || req.Method == http.MethodGet {
		return client.Do(req)
	}
	var resp *http.Response
	err := h.Do(point, func() error {
		var err error
		resp, err = client.Do(req)
		return err
	})
	if err != nil && resp != nil {
		resp.Body.Close()
		resp = nil
	}
	return resp, err
}
