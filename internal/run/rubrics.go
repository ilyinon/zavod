package run

import (
	"fmt"

	"reviewloop/internal/contract"
)

var reviewFocus = map[string]string{
	"review_correctness":   "Проверь требования и инварианты. Проследи основной путь, границы входа, частичный сбой, отмену, повтор команды и конкурирующие операции. Покажи достижимое ошибочное состояние.",
	"review_compatibility": "Найди существующих потребителей API, CLI, форматов и хранимых данных. Сверь старые вызовы, значения по умолчанию, миграцию, обновление и откат. Назови конкретного потребителя, который сломается.",
	"review_minimalism":    "Сопоставь каждый новый механизм с требованием. Ищи дублирование существующей реализации и лишние изменения вне задачи. Приведи конкретный более простой путь с теми же гарантиями. Не предлагай убирать необходимые проверки.",
	"review_consistency":   "Сверь границы модулей, обработку ошибок, соглашения проекта и тестовые паттерны с правилами и соседними реализациями. Покажи правило или прецедент и объясни практический ущерб от расхождения. Исключи личные предпочтения.",
}

const reviewEvidence = "Для каждого замечания укажи location (файл и символ либо пункт плана), scenario (условия, шаги, ожидаемое и фактическое поведение), impact (нарушенное требование и последствия), evidence (проверяемое основание), suggested_fix (минимальное исправление и регрессионный тест). В origin и scope_reason отдели новые дефекты от старых. Не выдавай предложенный тест за выполненный. Если дефектов нет, верни пустой findings."
const reviewPlan = "Проверь план. Сверь шаги и критерии приёмки с задачей и исходниками. Не считай отсутствие будущей реализации дефектом."
const reviewCode = "Проверь код. Сопоставь diff и результаты проверок с планом, задачей и исходным поведением."

func reviewPrompt(role, target string, plan bool) string {
	stage := reviewCode
	if plan {
		stage = reviewPlan
	}
	return fmt.Sprintf("%s Target version %s.\n%s\n%s", stage, target, reviewFocus[role], reviewEvidence)
}

// All reviewers and the adjudicator share one target. Changing any rubric
// invalidates cached jobs for that stage.
func reviewTarget(r contract.Run, plan bool) string {
	parts := []string{r.InputVersion, r.PlanVersion, contract.Digest(r.Profile.Models), "review-v2"}
	if !plan {
		parts = append(parts, r.CandidateSHA, r.Gates["checks"].Target)
	}
	for _, role := range contract.Reviewers {
		parts = append(parts, role, reviewPrompt(role, "", plan))
	}
	return contract.Digest(parts)
}
