export type Gate = {
  kind: string;
  target: string;
  sha: string;
  artifact_ids: string[];
  observed_at: string;
};
export type Finding = {
  id: string;
  reviewer: string;
  title: string;
  severity: string;
  location: string;
  scenario: string;
  impact: string;
  evidence: string;
  suggested_fix: string;
  origin: string;
  scope_reason: string;
};
export type ReviewRef = { path: string; line: number; symbol: string };
export type Decision = {
  severity?: string;
  origin?: string;
  refs?: ReviewRef[];
  counterargument?: string;
  evidence_level?: string;
  test_artifact_id?: string;
  finding_id: string;
  verdict: string;
  evidence: string;
};
export type ReviewMode = "strict" | "standard";
export type Run = {
  batch_id?: string;
  member?: {name: string; depends_on?: string[]; merged?: boolean};
  review_notes?: { note_id: number; text: string; suggestion?: boolean; pending?: boolean; category?: string; head_sha: string }[];
  id: string;
  key: string;
  repo: string;
  branch: string;
  base_sha: string;
  candidate_sha: string;
  task_text: string;
  phase: string;
  status: string;
  revision: number;
  input_version: string;
  input_artifacts?: string[];
  created_at: string;
  updated_at: string;
  plan: string;
  plan_version: string;
  feedback?: string;
  check_failure?: string;
  budgets: Record<string, { limit: number; consumed: number }>;
  gates: Record<string, Gate>;
  stop: {
    category: string;
    message: string;
    job_id?: string;
    budget?: string;
    review_source?: { stage: string; round: number; mode: ReviewMode };
  } | null;
  allowed_actions: string[];
  findings: Finding[];
  decisions: Decision[];
  profile: Profile;
  review_mode?: ReviewMode;
  effective_route?: string;
  next_poll_at_ms?: number;
  publication: {
    mr_iid: number;
    stale_reason?: string;
    merge_status?: string;
    ci_outcome?: string;
    job_evidence?: Record<string, { project_id: number; pipeline_id: number; job_id: number }>;
    mr_url: string;
    pipeline_id: number;
    status: string;
    jobs: Record<string, string>;
    observed_at: string;
    ready: boolean;
  } | null;
};
export type Profile = Record<string, unknown> & {
  execution?: { mode?: string };
  criteria?: { id: string; expected: string; manual?: boolean }[];
};
export type Batch = {
  workspace?: {key: string; status: string; plan: string; verified_set?: string; message?: string; artifacts?: string[]};
  id: string;
  title: string;
  revision: number;
  paused: boolean;
  parallelism: number;
  run_ids: string[];
};
export type Project = {
  id: string; name: string; mode: "local" | "project" | "workspace";
  repo?: string; base?: string; components?: string[]; jira: boolean;
  forge?: "GitHub" | "GitLab"; has_profile: boolean; regression: boolean; task_count: number;
};
export type ProjectTask = {
  id: string; key: string; task_text?: string; github_issue?: number; run_id?: string; batch_id?: string;
};
export type Snapshot = { tasks?: ProjectTask[]; sequence: number; runs: Run[]; batches: Batch[] };
export type Event = {
  sequence: number;
  type: string;
  run_id?: string;
  batch_id?: string;
  revision: number;
  occurred_at: string;
  data: unknown;
};
export type Job = {
  id: string;
  role: string;
  kind: string;
  round?: number;
  attempt_id?: string;
  target: string;
  status: string;
  attempts: number;
  attempt_limit: number;
  artifact_id: string;
  error: string;
  started_at: string;
  finished_at?: string;
};
export type Artifact = {
  id: string;
  kind: string;
  path: string;
  sha256: string;
  size: number;
  job_id?: string;
};
export type ArtifactPage = {
  artifact: Artifact;
  content: string;
  partial: boolean;
  next_cursor: string;
  size: number;
  updated_at?: string;
};
export type GraphNode = {
  id: string;
  kind: string;
  stage: string;
  label: string;
  status: string;
  artifact_ids: string[];
  workspace_path?: string;
  job_id?: string;
  job_title?: string;
  job_summary?: string;
  job_outcome?: string;
  job_plan?: string;
  job_blockers?: string[] | null;
  job_review?: {
    checks?: { name: string; status: string; reason: string; refs: ReviewRef[] }[];
    assessment?: string;
    findings?: { title: string; location: string }[];
    verdicts?: Record<string, number>;
  };
  round?: number;
  started_at?: string;
  finding_id?: string;
  target?: string;
};
export type Graph = {
  run_id: string;
  revision: number;
  target_version: string;
  sequence: number;
  nodes: GraphNode[];
  edges: { id: string; source: string; target: string; kind: string }[];
};
export class APIError extends Error {
  constructor(
    public code: string,
    message: string,
  ) {
    super(message);
  }
}
let sessionToken = "";
export async function api<T>(path: string, body?: unknown): Promise<T> {
  if (body !== undefined && !sessionToken) {
    const bootstrap = await api<{ token: string }>("/bootstrap");
    sessionToken = bootstrap.token;
  }
  const response = await fetch(`/api/v1${path}`, {
    method: body === undefined ? "GET" : "POST",
    headers:
      body === undefined
        ? {}
        : {
            "Content-Type": "application/json",
            "X-ReviewLoop-Token": sessionToken,
          },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!response.ok) {
    const value = await response.json().catch(() => ({
      code: "connection_error",
      message: `HTTP ${response.status}`,
    }));
    if (response.status === 403) sessionToken = "";
    throw new APIError(value.code, value.message);
  }
  return response.json() as Promise<T>;
}
export function acceptSequence(last: number, incoming: number): number {
  return incoming > last ? incoming : last;
}
export const statusLabels: Record<string, string> = {
  workspace_blocked: "Ждёт зависимости",
  workspace_local: "Ждёт общей проверки",
  workspace_ci: "Ждёт остальные CI",
  building: "В работе",
  validating: "Общие проверки",
  publishing: "Публикация и CI",
  releasing: "Проверка готовности",
  reopening: "Возврат в Draft",
  queued: "В очереди",
  running: "Выполняется",
  pending: "Ожидает",
  succeeded: "Завершено",
  check_passed: "Пройдена",
  attention_required: "Нужно действие",
  interrupted: "Прервано",
  verified_local: "Проверено локально",
  delivered: "Доставлено",
  cancelled: "Отменено",
  failed: "Ошибка",
  already_fixed: "Уже исправлено",
  major: "Существенное",
  minor: "Незначительное",
  confirmed: "Подтверждено",
  disproved: "Отклонено",
  unresolved: "Требует проверки",
  clarification_required: "Нужно уточнение",
  plan_prepared: "Подготовлен",
  plan_review_passed: "Ревью пройдено",
  budget_exhausted: "Лимит исчерпан",
  environment_error: "Ошибка окружения",
  provider_unavailable: "Провайдер недоступен",
};
export const stageLabels: Record<string, string> = {
  prepare: "Подготовка",
  plan: "План",
  plan_review: "Ревью плана",
  implement: "Реализация",
  checks: "Проверки",
  code_review: "Ревью кода",
  publish: "Публикация",
  await_ci: "Проверки CI",
  workspace_reviewer: "Ревью репозиториев",
  workspace_review: "Совместное ревью",
  verify_delivery: "Проверка доставки",
};
export const roleLabels: Record<string, string> = {
  test_generator: "Регрессионный тест",
  requirements: "Требования",
  failure_paths: "Сценарии сбоев",
  concurrency: "Конкурентность",
  consumers: "Потребители",
  migration: "Миграции",
  scope: "Границы задачи",
  reuse: "Повторное использование",
  boundaries: "Границы модулей",
  conventions: "Соглашения проекта",
  not_applicable: "Неприменимо",
  insufficient_evidence: "Недостаточно данных",
  planner: "Планировщик",
  author: "Автор",
  adjudicator: "Арбитр",
  diagnostician: "Диагностика",
  review_correctness: "Корректность",
  review_compatibility: "Совместимость",
  review_minimalism: "Минимальность",
  review_consistency: "Согласованность",
};
export function label(value: string) {
  return (
    statusLabels[value] ?? stageLabels[value] ?? roleLabels[value] ?? value
  );
}
