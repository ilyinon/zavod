package run

import (
	"encoding/json"
	"fmt"
	"io"
	"reviewloop/internal/contract"
	"strings"
)

type testSummary struct {
	Passed int    `json:"passed"`
	Empty  int    `json:"empty_packages"`
	Error  string `json:"error,omitempty"`
}

func testArgs(argv []string) []string {
	flags := []string{argv[0], "test", "-json", "-count=1"}
	return append(flags, argv[2:]...)
}

// Require complete test and package events. Package skips mean no test files.
func summarizeTests(output string, required []contract.TestName) (s testSummary) {
	dec := json.NewDecoder(strings.NewReader(output))
	active := map[contract.TestName]bool{}
	passed := map[contract.TestName]bool{}
	for {
		var event struct{ Action, Package, Test, Output string }
		err := dec.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			s.Error = "invalid go test JSON"
			return
		}
		id := contract.TestName{Package: event.Package, Test: event.Test}
		switch event.Action {
		case "start", "run":
			if id.Package == "" || active[id] || (event.Action == "run") != (id.Test != "") || id.Test != "" && !active[contract.TestName{Package: id.Package}] {
				s.Error = "invalid test start"
				return
			}
			active[id] = true
		case "skip", "pass":
			if !active[id] {
				s.Error = "missing test start"
				return
			}
			delete(active, id)
			if event.Action == "skip" {
				if id.Test != "" {
					s.Error = fmt.Sprintf("skipped %s/%s", id.Package, id.Test)
					return
				}
				s.Empty++
			} else if id.Test != "" {
				passed[id] = true
				s.Passed++
			}
		case "output":
			if id.Test == "" && strings.HasSuffix(strings.TrimSpace(event.Output), "(cached)") {
				s.Error = "cached result"
				return
			}
		case "pause", "cont", "bench", "build-output":
		default:
			s.Error = fmt.Sprintf("unexpected or failed event %q %s/%s", event.Action, id.Package, id.Test)
			return
		}
	}
	if len(active) > 0 {
		s.Error = "incomplete go test JSON"
		return
	}
	for _, id := range required {
		if !passed[id] {
			s.Error = fmt.Sprintf("missing %s/%s", id.Package, id.Test)
			return
		}
	}
	if s.Passed == 0 {
		s.Error = "no test passed"
	}
	return
}
