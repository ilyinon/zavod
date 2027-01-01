import type { Finding, Run } from "./api";

export function readReviewFeedback(feedback?: string) {
  try {
    const value: {
      review_stage?: string;
      review_round?: number;
      findings?: Finding[];
    } | null = JSON.parse(feedback ?? "");
    if (!Array.isArray(value?.findings)) return undefined;
    return {
      stage: value.review_stage,
      round: value.review_round,
      findings: value.findings.filter((finding) =>
        typeof finding?.title === "string" && typeof finding.id === "string"
      ),
    };
  } catch {
    return undefined;
  }
}

export function reviewBeforeStop(run: Pick<Run, "stop" | "phase" | "feedback" | "budgets" | "findings" | "decisions">) {
  if (run.stop?.category !== "budget_exhausted") return undefined;
  const codeBudget = run.phase === "implement" && run.stop.budget === "code_rounds";
  const planBudget = run.phase === "plan" && run.stop.budget === "plan_rounds";
  if (!codeBudget && !planBudget) return undefined;

  const feedback = readReviewFeedback(run.feedback);
  if (!feedback) return undefined;
  const source = run.stop.review_source;
  const stage = feedback.stage ?? source?.stage ?? (codeBudget ? "code_review" : undefined);
  const round = feedback.round ?? (source?.round || (codeBudget ? run.budgets.code_rounds?.consumed : undefined));
  const inFeedback = new Set(feedback.findings.map((finding) => finding.id));
  // Legacy feedback can contain non-blocking findings as well.
  const decisions = new Map(run.decisions.map((decision) => [decision.finding_id, decision.verdict]));
  const findings = run.findings.filter((finding) => {
    if (!inFeedback.has(finding.id)) return false;
    if (feedback.round !== undefined) return true;
    if (finding.origin === "preexisting_unrelated") return false;
    const verdict = decisions.get(finding.id);
    return source?.mode === "strict"
      ? verdict === "confirmed" || verdict === "minor"
      : verdict === "confirmed" && finding.severity === "major";
  }).sort((a, b) => Number(b.severity === "major") - Number(a.severity === "major"));
  return findings.length > 0 ? { stage, round, findings } : undefined;
}
