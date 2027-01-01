package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"

	"reviewloop/internal/contract"
)

type historyRound struct {
	Number      int            `json:"number"`
	Sequence    int64          `json:"sequence"`
	UpdatedAt   string         `json:"updated_at"`
	AfterReview int            `json:"after_review,omitempty"`
	Works       []*historyWork `json:"works,omitempty"`
	Checks      string         `json:"checks,omitempty"`
	Review      *historyReview `json:"review,omitempty"`
}

type historyWork struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Title   string `json:"title,omitempty"`
	Summary string `json:"summary,omitempty"`
	Error   string `json:"error,omitempty"`
}

type historyReview struct {
	Status   string           `json:"status"`
	Findings []historyFinding `json:"findings,omitempty"`
}

type historyFinding struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Location string `json:"location"`
	Verdict  string `json:"verdict,omitempty"`
	Blocking bool   `json:"blocking,omitempty"`
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	run, err := s.Service.Store.Get(ctx, id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	_, last, err := s.Service.Store.EventRange(ctx, id)
	if err != nil {
		respond(w, nil, err)
		return
	}

	rounds := map[int]*historyRound{}
	works := map[string]*historyWork{}
	var previous contract.Run
	var reworkRound int
	var reworkFeedback string
	roundAt := func(number int, event contract.Event) *historyRound {
		if rounds[number] == nil {
			rounds[number] = &historyRound{Number: number}
		}
		round := rounds[number]
		round.Sequence, round.UpdatedAt = event.Sequence, event.OccurredAt
		return round
	}

	for after := int64(0); after < last; {
		events, err := s.Service.Store.Events(ctx, after, id, 200)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if len(events) == 0 {
			break
		}
		after = events[len(events)-1].Sequence
		for _, event := range events {
			if event.Sequence > last {
				break
			}
			switch event.Type {
			case "job.queued", "job.started", "job.finished":
				var job contract.Job
				if err := json.Unmarshal(event.Data, &job); err != nil {
					respond(w, nil, err)
					return
				}
				if job.Role != "author" || job.Kind != "implement" || job.Round < 1 {
					continue
				}
				round := roundAt(job.Round, event)
				work := works[job.ID]
				if work == nil {
					work = &historyWork{ID: job.ID}
					works[job.ID] = work
					round.Works = append(round.Works, work)
					if reworkRound != 0 && reworkFeedback == previous.Feedback {
						round.AfterReview = reworkRound
					}
				}
				work.Status, work.Error = job.Status, previewText(job.Error, 500)
				if job.Status == "succeeded" && job.ArtifactID != "" {
					work.Title, work.Summary = s.authorResultText(ctx, run.Key, job)
				}

			case "run.created", "run.changed", "control.applied":
				var current contract.Run
				if err := json.Unmarshal(event.Data, &current); err != nil {
					respond(w, nil, err)
					return
				}
				if current.Phase == "checks" && current.Status == "running" {
					number := current.Budgets["code_rounds"].Consumed + 1
					if rounds[number] != nil {
						roundAt(number, event).Checks = historyCheckStatus(current)
					}
				}
				if current.Phase == "code_review" && current.CodeRound > 0 {
					round := roundAt(current.CodeRound, event)
					round.Checks = historyCheckStatus(current)
					round.Review = &historyReview{Status: current.Status}
				}
				if event.Type == "run.changed" && previous.Phase == "code_review" && previous.CodeRound > 0 &&
					current.Phase != "code_review" && current.Status == "running" {
					round := roundAt(previous.CodeRound, event)
					round.Review = completedHistoryReview(current)
					if round.Review.Status == "rework" {
						reworkRound, reworkFeedback = round.Number, current.Feedback
					}
				}
				previous = current
			}
		}
	}
	result := make([]*historyRound, 0, len(rounds))
	for _, round := range rounds {
		result = append(result, round)
	}
	slices.SortFunc(result, func(a, b *historyRound) int { return b.Number - a.Number })
	respond(w, result, nil)
}

func historyCheckStatus(run contract.Run) string {
	if run.Phase == "checks" && run.CheckFailure != "" {
		return "failed"
	}
	if gate, ok := run.Gates["checks"]; ok && gate.SHA == run.CandidateSHA {
		return "succeeded"
	}
	if run.Phase == "checks" {
		return "running"
	}
	return ""
}

func completedHistoryReview(run contract.Run) *historyReview {
	review := &historyReview{Status: "rework"}
	if gate, ok := run.Gates["code"]; ok && gate.SHA == run.CandidateSHA {
		review.Status = "accepted"
	}
	decisions := make(map[string]contract.Decision, len(run.Decisions))
	for _, decision := range run.Decisions {
		decisions[decision.FindingID] = decision
	}
	for _, finding := range run.Findings {
		decision := decisions[finding.ID]
		review.Findings = append(review.Findings, historyFinding{
			ID: finding.ID, Title: finding.Title, Location: finding.Location, Verdict: decision.Verdict,
			Blocking: review.Status == "rework" && run.ReviewMode.Blocks(finding, decision),
		})
	}
	return review
}
