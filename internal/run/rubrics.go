package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
	"reviewloop/internal/workspace"
)

const reviewEvidence = "В checks пройди каждую обязательную категорию ровно один раз. Для каждого статуса, в том числе not_applicable, объясни reason и приведи refs. Каждая ссылка содержит path (head/..., base/... или artifacts/plan.md), номер непустой строки line с единицы и symbol (точный Go-идентификатор на ней либо пустая строка). Покрой все обязательные файлы. При нехватке данных выбери insufficient_evidence и complete=false. Для каждого failed укажи замечание с check равным имени проверки, location ровно path:line из её refs, scenario, impact, evidence, suggested_fix и регрессионный тест. В origin и scope_reason отдели новые дефекты от старых. Без дефектов верни пустой findings."
const reviewPlan = "Проверь план. Сверь критерии приёмки с задачей и исходниками. Не считай отсутствие будущей реализации дефектом."
const reviewCode = "Проверь код. Сопоставь diff и результаты проверок с планом, задачей и исходным поведением."
const judgePrompt = "Верни одно решение на каждый finding_id. confirmed соответствует major, minor соответствует minor. Для disproved приведи контрдоказательство. Укажи counterargument и evidence с refs в формате path, line, symbol (точный Go-идентификатор на строке или пустая строка). Для preexisting_unrelated обязательна ссылка на base/. Используй reproduced только при подтверждённом контроллером тесте этого замечания. Findings:\n"

func reviewPrompt(role, target string, plan bool) string {
	stage := reviewCode
	if plan {
		stage = reviewPlan
	}
	return fmt.Sprintf("%s Target version %s.\nКатегории %v.\n%s", stage, target, review.Categories[role], reviewEvidence)
}
func reviewTarget(r contract.Run, plan bool) string {
	parts := []string{r.InputVersion, r.PlanVersion, r.BaseSHA, r.CandidateSHA, contract.Digest(r.Profile.Models), "review-v3", judgePrompt}
	if !plan {
		parts = append(parts, r.Gates["checks"].Target)
	}
	for _, role := range contract.Reviewers {
		parts = append(parts, role, reviewPrompt(role, "", plan))
	}
	return contract.Digest(parts)
}

type jobPolicy struct {
	signals  string
	validate func([]byte) error
}

func (e *Engine) reviewContext(ctx context.Context, r contract.Run, plan bool) (string, review.Context, error) {
	dir := e.Store.RunDir(r.ID)
	changed, err := workspace.Git(ctx, filepath.Join(dir, "work"), "diff", "--name-only", "--no-renames", "-z", r.BaseSHA, r.CandidateSHA, "--")
	if err != nil {
		return "", review.Context{}, err
	}
	var paths []string
	if changed != "" {
		paths = strings.Split(strings.TrimSuffix(changed, "\x00"), "\x00")
	}
	root, err := workspace.Snapshot(ctx, dir, r, "validation-"+contract.ID())
	if err != nil {
		return "", review.Context{}, err
	}
	c, err := review.Build(root, paths, plan)
	if err != nil {
		os.RemoveAll(root)
		return "", c, err
	}
	return root, c, nil
}

// EvaluateCandidate runs one real check/review round on a disposable fixture.
// It never enters implementation, repair or publication.
func (e *Engine) EvaluateCandidate(ctx context.Context, r contract.Run) error {
	if r.Publish || r.Phase != "checks" || r.CheckFailure != "" {
		return fmt.Errorf("invalid evaluation state")
	}
	if err := e.checks(ctx, r); err != nil {
		return err
	}
	checked, err := e.Store.Get(ctx, r.ID)
	if err != nil {
		return err
	}
	if checked.Phase != "code_review" {
		return fmt.Errorf("evaluation check failed: %s", checked.CheckFailure)
	}
	return e.reviews(ctx, checked, false)
}
