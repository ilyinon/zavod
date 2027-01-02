package run

import (
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
)

func fileHints(r contract.Run) string {
	// Prioritize the latest correction and approved plan over older prose.
	return strings.Join([]string{r.Feedback, r.Plan, r.Task}, "\n")
}

func attachEvents(s *review.Signals, r contract.Run) {
	s.Task, s.Plan, s.Topics = r.Task, r.Plan, r.Profile.SkillTopics
	if r.FeedbackSource != "" {
		s.Feedback = r.Feedback
	}
	s.MultipleSources = len(r.Documents) > 1
	s.Criteria = len(r.Profile.Criteria) > 0
	s.Bugfix = r.Bugfix
	s.Recheck = len(pending(r, "code_review")) > 0 || len(pending(r, "plan_review")) > 0
	s.Stalled = r.UnchangedReviews > 0 || (r.NoProgress > 0 && r.FeedbackSource != "")
	s.MRFeedback = r.FeedbackSource == "mr_feedback"
	s.CIFailure = r.FeedbackSource == "ci_failure"
	s.Repair = r.FeedbackSource == "check_failure" || r.FeedbackSource == "review"
	s.GitLab = r.Profile.GitLab != nil
	s.GitHub = r.Profile.GitHub != nil
	s.ExtraContext = len(r.Documents) > 0 || len(r.Profile.ContextFiles) > 0 || len(r.Notes) > 0
	// Older runs stored only a text prefix. Never infer an MR command from prose.
	if r.FeedbackSource == "" && r.CheckFailure != "" && strings.HasPrefix(r.CheckFailure, "CI ") {
		s.CIFailure = true
	}
}
