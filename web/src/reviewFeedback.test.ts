import { expect, it } from "vitest";
import type { Finding } from "./api";
import { reviewBeforeStop } from "./reviewFeedback";

const major = { id: "major", title: "Существенная проблема", severity: "major", origin: "introduced" } as Finding;
const minor = { id: "minor", title: "Мелкая проблема", severity: "minor", origin: "introduced" } as Finding;

const run: Parameters<typeof reviewBeforeStop>[0] = {
  phase: "implement",
  stop: { category: "budget_exhausted", budget: "code_rounds", message: "Исчерпан лимит" },
  budgets: { code_rounds: { consumed: 3, limit: 3 } },
  findings: [minor, major],
  decisions: [{ finding_id: major.id, verdict: "confirmed", evidence: "" }, { finding_id: minor.id, verdict: "minor", evidence: "" }],
};

it("uses only proven blockers for legacy stops, even after the mode has changed", () => {
  const stored = {
    ...run, review_mode: "strict", feedback: JSON.stringify({ findings: [minor, major] }),
  };
  const review = reviewBeforeStop(stored);
  expect(review).toEqual({ stage: "code_review", round: 3, findings: [major] });
});

it("preserves the source round and includes small findings that actually blocked a strict review", () => {
  const review = reviewBeforeStop({
    ...run,
    feedback: JSON.stringify({ review_stage: "code_review", review_round: 2, findings: [minor] }),
  });
  expect(review).toEqual({ stage: "code_review", round: 2, findings: [minor] });
  expect(reviewBeforeStop({ ...run, stop: null })).toBeUndefined();
});

it("uses the historical mode for legacy feedback and ignores unrelated or rejected findings", () => {
  const unrelated = { ...major, id: "unrelated", origin: "preexisting_unrelated" };
  const rejected = { ...minor, id: "rejected" };
  const stored = {
    ...run,
    review_mode: "standard",
    stop: { ...run.stop!, review_source: { stage: "code_review", round: 2, mode: "strict" as const } },
    feedback: JSON.stringify({ findings: [minor, unrelated, rejected] }),
    findings: [minor, unrelated, rejected],
    decisions: [
      run.decisions[1],
      { finding_id: unrelated.id, verdict: "confirmed", evidence: "" },
      { finding_id: rejected.id, verdict: "disproved", evidence: "" },
    ],
  };
  expect(reviewBeforeStop(stored)).toEqual({ stage: "code_review", round: 2, findings: [minor] });
});
